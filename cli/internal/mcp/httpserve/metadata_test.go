// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAuthorizationMetadataUsesIssuerWellKnownPath(t *testing.T) {
	for _, path := range []string{"", "/", "/tenant", "/tenant/", "/tenant%2Fname"} {
		t.Run(path, func(t *testing.T) {
			// Given.
			var issuer string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.EscapedPath() != "/.well-known/oauth-authorization-server"+strings.TrimSuffix(path, "/") {
					http.NotFound(w, req)
					return
				}
				fmt.Fprintf(w, `{"issuer":%q}`, issuer)
			}))
			defer upstream.Close()
			issuer = upstream.URL + path
			cache := &metadataCache{issuer: issuer, client: upstream.Client(), now: time.Now, observe: newMetrics().cache}
			// When.
			body, err := cache.get(t.Context())
			// Then.
			require.NoError(t, err)
			require.JSONEq(t, fmt.Sprintf(`{"issuer":%q}`, issuer), string(body))
		})
	}
}

func TestMetadataCallerCancellationDoesNotPoisonOtherRequests(t *testing.T) {
	// Given.
	entered := make(chan struct{})
	var calls atomic.Int32
	var issuer string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-request.Context().Done()
			return
		}
		fmt.Fprintf(w, `{"issuer":%q}`, issuer)
	}))
	defer upstream.Close()
	issuer = upstream.URL
	cache := &metadataCache{issuer: issuer, client: upstream.Client(), now: time.Now, observe: newMetrics().cache}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := cache.get(ctx); done <- err }()
	<-entered
	cancel()
	require.Error(t, <-done)
	// When: a different request needs metadata immediately after the disconnect.
	body, err := cache.get(t.Context())
	// Then.
	require.NoError(t, err)
	require.JSONEq(t, fmt.Sprintf(`{"issuer":%q}`, issuer), string(body))
	require.Equal(t, int32(2), calls.Load())
}

func TestAuthorizationMetadataServesCachedDocumentAfterRefreshFailure(t *testing.T) {
	// Given.
	now := time.Now()
	var calls atomic.Int32
	var issuer string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) > 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"issuer":%q,"token_endpoint":%q}`, issuer, issuer+"/oauth2/token")
	}))
	defer upstream.Close()
	issuer = upstream.URL
	cache := &metadataCache{
		issuer: issuer, client: upstream.Client(), now: func() time.Time { return now },
		observe: newMetrics().cache,
	}
	first, err := cache.get(t.Context())
	require.NoError(t, err)
	now = now.Add(time.Hour + time.Second)
	// When.
	stale, err := cache.get(t.Context())
	// Then.
	require.NoError(t, err)
	require.Equal(t, first, stale)
	require.Equal(t, int32(2), calls.Load())
}

func TestAuthorizationMetadataRefusesOversizedAndWrongIssuerDocuments(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		t.Run(fmt.Sprint(oversized), func(t *testing.T) {
			// Given.
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if oversized {
					w.WriteHeader(http.StatusOK)
					if _, err := w.Write(make([]byte, (1<<20)+1)); err != nil {
						return
					}
					return
				}
				fmt.Fprint(w, `{"issuer":"https://other.example"}`)
			}))
			defer upstream.Close()
			cache := &metadataCache{issuer: upstream.URL, client: upstream.Client(), now: time.Now, observe: newMetrics().cache}
			// When.
			_, err := cache.get(t.Context())
			// Then.
			require.ErrorIs(t, err, errMetadata)
		})
	}
}
