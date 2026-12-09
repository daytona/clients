// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestDoBodyLimit(t *testing.T) {
	for _, test := range []struct {
		name    string
		body    string
		limit   int64
		chunked bool
		want    string
		err     error
	}{
		{name: "below", body: "abc", limit: 4, want: "abc"},
		{name: "exact", body: "abc", limit: 3, want: "abc"},
		{name: "over", body: "abcd", limit: 3, want: "abc", err: sandboxtools.ErrBodyLimit},
		{name: "chunked over", body: "abcd", limit: 3, chunked: true, want: "abc", err: sandboxtools.ErrBodyLimit},
		{name: "zero", body: "a", limit: 0, err: sandboxtools.ErrBodyLimit},
		{name: "empty", limit: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.Handle("GET /bytes", func(w http.ResponseWriter, r *http.Request) {
				if test.chunked {
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Error(err)
						return
					}
				}
				if _, err := io.WriteString(w, test.body); err != nil {
					t.Error(err)
				}
			})
			req := httptest.NewRequestWithContext(t.Context(), "GET", "/bytes", nil)
			// When
			response, err := d.Do(t.Context(), req, test.limit, sandboxtools.DoOptions{})
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()
			body, err := io.ReadAll(response.Body)
			// Then
			require.ErrorIs(t, err, test.err)
			require.Equal(t, test.want, string(body))
		})
	}
}

func TestDoReturnsRedirectWithoutFollowing(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	var followed atomic.Bool
	d.Handle("GET /redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	d.Handle("GET /target", func(w http.ResponseWriter, r *http.Request) {
		followed.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/redirect", nil))
	// Then
	require.Equal(t, http.StatusFound, response.status)
	require.Equal(t, "/target", response.header.Get("Location"))
	require.False(t, followed.Load())
}

func TestDoRejectsNonRelativeTargetsAndNegativeLimits(t *testing.T) {
	for _, test := range []struct {
		target string
		limit  int64
	}{
		{target: "https://example.invalid/info", limit: 100},
		{target: "//example.invalid/info", limit: 100},
		{target: "info", limit: 100},
		{target: "/info#fragment", limit: 100},
		{target: "/info", limit: -1},
	} {
		t.Run(test.target, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			req, err := http.NewRequestWithContext(t.Context(), "GET", test.target, nil)
			require.NoError(t, err)
			// When
			response, err := d.Do(t.Context(), req, test.limit, sandboxtools.DoOptions{})
			if response != nil {
				require.NoError(t, response.Body.Close())
			}
			// Then
			require.Nil(t, response)
			require.ErrorIs(t, err, sandboxtest.ErrInvalidRequest)
			require.Empty(t, d.Requests())
		})
	}
}

func TestOutcomeInterceptsBeforeDelivery(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.PutFile("/workspace/a", []byte("old"))
	want := sandboxtools.OutcomeError{Status: 503, Code: "SANDBOX_WAKING", Delivery: sandboxtools.NotDelivered}
	d.SetOutcome(func(r *http.Request) *sandboxtools.OutcomeError {
		d.SetQuietReads(false) // A callback may call synchronized fixture methods.
		if r.URL.Host != "" || r.URL.Path != "/files/upload" {
			t.Errorf("outcome received a non-relative request: %s", r.URL)
		}
		return &want
	})
	// When
	response, err := d.Do(t.Context(), uploadRequest(t, "/files/upload?path=/workspace/a", oneFile("new")), 1024, sandboxtools.DoOptions{})
	if response != nil {
		require.NoError(t, response.Body.Close())
	}
	// Then
	require.Nil(t, response)
	var outcome *sandboxtools.OutcomeError
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, want, *outcome)
	require.NotSame(t, &want, outcome)
	require.Equal(t, []byte("old"), d.File("/workspace/a"))
	require.Len(t, d.Requests(), 1)
}

func TestRequestsPreserveQueryOptionsAndCallerURL(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/files?path=%2Fworkspace&depth=1", nil)
	before := req.URL.String()
	// When
	response, err := d.Do(t.Context(), req, 1024, sandboxtools.DoOptions{Quiet: true})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	_, err = io.Copy(io.Discard, response.Body)
	require.NoError(t, err)
	// Then
	recorded := d.Requests()
	require.Len(t, recorded, 1)
	require.Equal(t, "GET", recorded[0].Method)
	require.Equal(t, "/files", recorded[0].Path)
	require.Equal(t, "/workspace", recorded[0].Query.Get("path"))
	require.True(t, recorded[0].Options.Quiet)
	require.Equal(t, before, req.URL.String())
	recorded[0].Query.Set("path", "/mutated")
	require.Equal(t, "/workspace", d.Requests()[0].Query.Get("path"))
}

func TestRequestsSendTheQueryAsOfSending(t *testing.T) {
	for name, transport := range map[string]func(*sandboxtest.Daemon) sandboxtools.Daemon{
		"HTTP":       func(d *sandboxtest.Daemon) sandboxtools.Daemon { return d },
		"in process": func(d *sandboxtest.Daemon) sandboxtools.Daemon { return d.InProcess() },
	} {
		t.Run(name, func(t *testing.T) {
			// Given: a request built with one listing depth, and options that
			// give another when it is sent.
			d := sandboxtest.New(t)
			d.PutFile("/workspace/a/b/c", []byte("x"))
			req := httptest.NewRequestWithContext(t.Context(), "GET", "/files?path=%2Fworkspace&depth=3", nil)
			before := req.URL.String()
			// When
			response, err := transport(d).Do(t.Context(), req, 1<<20, sandboxtools.DoOptions{
				QueryAtSend: func() url.Values { return url.Values{"path": {"/workspace"}, "depth": {"1"}} },
			})
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			// Then: the daemon served and recorded the query as of sending.
			require.Equal(t, http.StatusOK, response.StatusCode, string(body))
			require.NotContains(t, string(body), "/workspace/a/b")
			require.Equal(t, "1", d.Requests()[0].Query.Get("depth"))
			require.Equal(t, before, req.URL.String())
		})
	}
}
