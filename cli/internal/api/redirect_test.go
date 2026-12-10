// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
)

// redirecting starts a server answering every request with status and a
// Location naming a second server, and returns its URL and the number of
// requests that reached the second one.
func redirecting(t *testing.T, status int) (string, *atomic.Int32) {
	t.Helper()
	var reached atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/elsewhere?signature=private")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusNotModified {
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"from the body"}`))
		}
	}))
	t.Cleanup(origin.Close)
	return origin.URL, &reached
}

func requireRedirectError(t *testing.T, err error, status int) {
	t.Helper()
	require.Error(t, err)
	var ae *APIError
	require.True(t, errors.As(err, &ae), "want an *APIError, got %T: %v", err, err)
	require.Equal(t, status, ae.Status)
	require.ErrorContains(t, err, "unexpected redirect (the CLI does not follow redirects)")
	require.NotContains(t, err.Error(), "signature")
	require.NotContains(t, err.Error(), "from the body")
	require.Empty(t, ae.Code)
	require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
	require.Equal(t, cerr.SourceCLI, cerr.DetailsOf(err).Source)
}

func TestDo_refusesRedirects(t *testing.T) {
	// Every 3xx, including those Go's client never follows (300, 304, 305) and
	// the range's upper bound.
	for _, status := range []int{http.StatusMultipleChoices, http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusNotModified, http.StatusUseProxy, http.StatusTemporaryRedirect, http.StatusPermanentRedirect, 399} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			// Given an API that answers with a redirect.
			base, reached := redirecting(t, status)
			// When the CLI calls it.
			var out map[string]any
			err := New(base, "tok", "test").Do(t.Context(), http.MethodGet, "/sandboxes", nil, nil, &out)
			// Then the redirect is an error carrying its status, and is not followed.
			requireRedirectError(t, err, status)
			require.ErrorContains(t, err, "GET /sandboxes: HTTP ")
			require.Zero(t, reached.Load())
		})
	}
}

func TestStream_refusesRedirects(t *testing.T) {
	base, reached := redirecting(t, http.StatusFound)
	for name, stream := range map[string]func(*Client) error{
		"Stream": func(c *Client) error {
			_, err := c.Stream(t.Context(), http.MethodGet, "/x", nil, nil, "")
			return err
		},
		"StreamNoTimeout": func(c *Client) error {
			_, err := c.StreamNoTimeout(t.Context(), http.MethodGet, "/x", nil, nil, "")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			requireRedirectError(t, stream(New(base, "tok", "test")), http.StatusFound)
			require.Zero(t, reached.Load())
		})
	}
}

func TestDo_refusesRedirects_withACallerSuppliedHTTPClient(t *testing.T) {
	// Given a client whose HTTP client was replaced by one with Go's default
	// redirect policy.
	base, reached := redirecting(t, http.StatusFound)
	c := New(base, "tok", "test")
	c.HTTP = &http.Client{}
	// When it calls the API, then the redirect is still refused.
	requireRedirectError(t, c.Do(t.Context(), http.MethodGet, "/x", nil, nil, nil), http.StatusFound)
	require.Zero(t, reached.Load())
}

func TestNoRedirects(t *testing.T) {
	require.ErrorIs(t, NoRedirects(nil).CheckRedirect(nil, nil), http.ErrUseLastResponse)
	base := &http.Client{}
	cp := NoRedirects(base)
	require.NotSame(t, base, cp)
	require.Nil(t, base.CheckRedirect)
	require.ErrorIs(t, New("http://unused.invalid", "", "t").HTTP.CheckRedirect(nil, nil), http.ErrUseLastResponse)
}
