// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestForgetSandboxDoesNotRestoreInflightAccess(t *testing.T) {
	testInflightAccessInvalidation(t, func(profile *Profile) { profile.ForgetSandbox("s1") }, true)
}

func TestInvalidateSandboxDoesNotRestoreInflightAccess(t *testing.T) {
	testInflightAccessInvalidation(t, func(profile *Profile) { profile.InvalidateSandbox("s1", "sandbox-1") }, false)
}

func testInflightAccessInvalidation(t *testing.T, invalidate func(*Profile), forgetRoute bool) {
	t.Helper()
	// Given: an old-region mint is still in flight when a migration drops access.
	started, release := make(chan struct{}), make(chan struct{})
	var reads, mints atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy-%d.example.test"}`, reads.Add(1))
		case "/sandboxes/s1/access-token":
			mint := mints.Add(1)
			if mint == 1 {
				close(started)
				select {
				case <-release:
				case <-req.Context().Done():
					return
				}
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`, mint, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	profile := NewProfile(profileApp(t, server.URL))
	done := make(chan error, 1)
	go func() {
		_, err := profile.Sandbox(t.Context(), "s1")
		done <- err
	}()
	<-started
	invalidate(profile)
	close(release)
	require.NoError(t, <-done)

	// When: the next call needs the sandbox after migration.
	access, err := profile.Sandbox(t.Context(), "s1")

	// Then: completion of the old mint did not restore stale routing or access.
	require.NoError(t, err)
	expectedURL := "https://proxy-1.example.test/s1"
	if forgetRoute {
		expectedURL = "https://proxy-2.example.test/s1"
	}
	require.Equal(t, expectedURL, access.URL)
	require.Equal(t, "sandbox-2", access.Token)
}
