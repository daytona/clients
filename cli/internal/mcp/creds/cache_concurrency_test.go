// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProfileUnauthorizedLeavesConcurrentRequestIntact(t *testing.T) {
	// Given: two independent clients using one cached project token.
	started, release := make(chan struct{}), make(chan struct{})
	var healthyCalls, refusedCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/healthy" {
			healthyCalls.Add(1)
			assert.Equal(t, "Bearer old", req.Header.Get("Authorization"))
			close(started)
			select {
			case <-release:
			case <-req.Context().Done():
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		refusedCalls.Add(1)
		if req.Header.Get("Authorization") == "Bearer old" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		assert.Equal(t, "Bearer fresh", req.Header.Get("Authorization"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	a := profileApp(t, server.URL)
	a.CredentialSource = "profile-oidc"
	a.Profile.OrgID = "org"
	a.Profile.ProjectByOrg = map[string]string{"org": "00000000-0000-0000-0000-000000000001"}
	a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) { return "fresh", nil }
	current := "old"
	a.PlatformTokenFn = func(_ context.Context, _, rejected string) (string, bool, error) {
		if rejected != "" {
			current = "fresh"
		}
		return current, true, nil
	}
	profile := NewProfile(a)
	healthy, err := profile.API(t.Context())
	require.NoError(t, err)
	refused, err := profile.API(t.Context())
	require.NoError(t, err)
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { done <- healthy.Do(ctx, http.MethodGet, "/healthy", nil, nil, nil) }()
	<-started

	// When: only the other request receives a 401 and refreshes.
	err = refused.Do(ctx, http.MethodPost, "/refused", nil, nil, nil)
	close(release)

	// Then: the held request keeps its own bearer and completes exactly once.
	require.NoError(t, err)
	require.NoError(t, <-done)
	require.Equal(t, "old", healthy.Credential)
	require.Equal(t, "old", refused.Credential)
	require.Equal(t, int32(1), healthyCalls.Load())
	require.Equal(t, int32(2), refusedCalls.Load())
}
