// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestServedURLAllowed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw, configured string
		want            bool
	}{
		{"https://region.example/v2", "https://api.example", true},
		{"HTTPS://region.example", "https://api.example", true},
		{"http://192.0.2.1/v2", "https://api.example", false},
		{"http://region.example", "https://api.example", false},
		{"http://127.0.0.1:43123", "https://api.example", true},
		{"http://localhost:43123/v2", "https://api.example", true},
		{"http://LOCALHOST", "https://api.example", true},
		{"http://[::1]:43123", "https://api.example", true},
		{"http://127.0.0.2", "https://api.example", false},
		{"http://192.0.2.1/v2", "http://api.dev.example:3000", true},
		{"http://192.0.2.1/v2", "HTTP://api.dev.example", true},
		{"http://192.0.2.1/v2", "", false},
		{"ws://region.example", "http://api.dev.example", false},
		{"//region.example", "https://api.example", false},
		{"https://", "https://api.example", false},
		{"https://region.example\x7f", "https://api.example", false},
		{" https://region.example", "https://api.example", false},
		{"https://region.example ", "https://api.example", false},
	}
	for _, tt := range tests {
		require.Equal(t, tt.want, ServedURLAllowed(tt.raw, tt.configured), "%q via %q", tt.raw, tt.configured)
	}
}

func TestWithBaseURL_refusesAPlainHTTPRegionalBaseBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	// Given a client configured for an https API.
	var requests atomic.Int32
	transport := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, context.Canceled
	})
	home := New("https://api.example", "secret-key", "t")
	home.HTTP.Transport = transport
	// When a region publishes a plain http API URL for a public host.
	regional := home.WithBaseURL("http://192.0.2.1/v2")
	err := regional.Do(context.Background(), http.MethodGet, "/sandboxes", nil, nil, nil)
	// Then no request is sent and the error names neither the URL nor the credential.
	require.Error(t, err)
	require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
	require.Contains(t, err.Error(), "regional API URL that does not use https")
	require.NotContains(t, err.Error(), "192.0.2.1")
	require.NotContains(t, err.Error(), "secret-key")
	require.Zero(t, requests.Load())
	require.Same(t, err, regional.BaseURLError())
	// A later copy of the refused client keeps the configured API URL.
	require.Error(t, regional.WithBaseURL("http://192.0.2.2").BaseURLError())
	require.NoError(t, regional.WithBaseURL("https://region.example").BaseURLError())
}

func TestWithBaseURL_acceptsHTTPSAndLoopbackOrHTTPDeploymentBases(t *testing.T) {
	t.Parallel()
	// Given a regional API on a loopback host and one over https.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	t.Cleanup(plain.Close)
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	t.Cleanup(secure.Close)
	home := New("https://api.example", "k", "t")
	// When the CLI, configured for an https API, sends requests to them.
	require.NoError(t, home.WithBaseURL(plain.URL).Do(context.Background(), http.MethodGet, "/regions", nil, nil, nil))
	tlsHome := *home
	tlsHome.HTTP = secure.Client()
	require.NoError(t, tlsHome.WithBaseURL(secure.URL).Do(context.Background(), http.MethodGet, "/regions", nil, nil, nil))
	// Then both are sent, and a deployment configured with http may name
	// another plain http API.
	require.NoError(t, New("http://api.dev.example:3000", "k", "t").WithBaseURL("http://192.0.2.1").BaseURLError())
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
