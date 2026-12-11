// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
)

// redirectingToolbox starts a server answering every request with a 302 to a
// second server, and returns its URL and the requests the second one got.
func redirectingToolbox(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var reached atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, target.URL+"/elsewhere?signature=private", http.StatusFound)
	}))
	t.Cleanup(origin.Close)
	return origin.URL, &reached
}

func requireToolboxRedirectError(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var ae *api.APIError
	require.True(t, errors.As(err, &ae), "want an *api.APIError, got %T: %v", err, err)
	require.Equal(t, http.StatusFound, ae.Status)
	require.ErrorContains(t, err, "HTTP 302: unexpected redirect (the CLI does not follow redirects)")
	require.NotContains(t, err.Error(), "signature")
	require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
	require.Equal(t, cerr.SourceCLI, cerr.DetailsOf(err).Source)
}

func TestToolboxRequests_refuseRedirects(t *testing.T) {
	// Given a toolbox proxy that answers with a redirect.
	base, reached := redirectingToolbox(t)
	client := New(api.New(base, "tok", "test"))
	// When a toolbox request is sent.
	err := client.GetJSON(t.Context(), "/files", nil, &map[string]any{})
	// Then the redirect is an error carrying its status, and is not followed.
	requireToolboxRedirectError(t, err)
	require.Zero(t, reached.Load())
}

func TestSignedDownload_refusesRedirects(t *testing.T) {
	base, reached := redirectingToolbox(t)
	err := transferClient().DownloadFile(t.Context(), base+"/files/download?signature=private", filepath.Join(t.TempDir(), "out"))
	requireToolboxRedirectError(t, err)
	require.ErrorContains(t, err, "GET /files/download: ")
	require.Zero(t, reached.Load())
}

func TestSignedDownloadTo_refusesRedirects(t *testing.T) {
	base, reached := redirectingToolbox(t)
	var out strings.Builder
	_, err := transferClient().DownloadTo(t.Context(), base+"/files/download?signature=private", &out)
	requireToolboxRedirectError(t, err)
	require.Empty(t, out.String())
	require.Zero(t, reached.Load())
}

func TestSignedUpload_refusesRedirects(t *testing.T) {
	base, reached := redirectingToolbox(t)
	err := transferClient().UploadReader(t.Context(), base+"/files/upload?signature=private", "local", "/remote/file", strings.NewReader("payload"))
	requireToolboxRedirectError(t, err)
	require.ErrorContains(t, err, "POST /files/upload: ")
	require.Zero(t, reached.Load())
}

func TestSignedUpload_doesNotReadARedirectBody(t *testing.T) {
	// Given a redirect whose body never ends.
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
		chunk := []byte(strings.Repeat("x", 32<<10))
		for r.Context().Err() == nil {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(origin.Close)
	// When uploading to it, then the redirect error returns without reading the body.
	done := make(chan error, 1)
	go func() {
		done <- transferClient().UploadReader(t.Context(), origin.URL+"/files/upload", "local", "/remote/file", strings.NewReader("payload"))
	}()
	select {
	case err := <-done:
		requireToolboxRedirectError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the upload kept reading the redirect body")
	}
}
