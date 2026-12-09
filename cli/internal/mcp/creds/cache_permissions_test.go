// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProfileSecretPermissionsRequireCompleteArray(t *testing.T) {
	for _, test := range []struct {
		name, body     string
		allowed, known bool
	}{
		{"read", `{"project_permissions":["read:secrets"]}`, true, true},
		{"wildcard", `{"project_permissions":["*"]}`, true, true},
		{"no read", `{"project_permissions":["read:sandboxes"]}`, false, true},
		{"empty", `{"project_permissions":[]}`, false, true},
		{"missing", `{}`, false, false},
		{"null field", `{"project_permissions":null}`, false, false},
		{"null member", `{"project_permissions":[null]}`, false, false},
		{"wrong type", `{"project_permissions":"read:secrets"}`, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: only an actual complete permission array proves absence.
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				assert.Equal(t, "/api-keys/current", req.URL.Path)
				assert.Equal(t, "Bearer static-key", req.Header.Get("Authorization"))
				reads++
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			profile := NewProfile(profileApp(t, server.URL))
			// When: a repeated lookup uses only a previously successful read.
			for range 2 {
				allowed, err := profile.CanReadSecrets(t.Context())
				// Then.
				require.Equal(t, test.allowed, allowed)
				require.Equal(t, test.known, err == nil)
			}
			if test.known {
				require.Equal(t, 1, reads)
			} else {
				require.Equal(t, 2, reads)
			}
		})
	}
}

func TestProfileSecretPermissionsCacheExpiresAndDoesNotCacheFailure(t *testing.T) {
	// Given: a successful no-read result becomes stale, then its refresh fails.
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads++
		switch reads {
		case 1:
			_, _ = io.WriteString(w, `{"project_permissions":["read:sandboxes"]}`)
		case 2:
			w.WriteHeader(503)
		default:
			_, _ = io.WriteString(w, `{"project_permissions":["read:secrets"]}`)
		}
	}))
	defer server.Close()
	profile := NewProfile(profileApp(t, server.URL))
	// The cache's clock is injected; no real-time sleeps or wall-clock expiry.
	now := time.Now()
	profile.permissions.now = func() time.Time { return now }
	first, err := profile.CanReadSecrets(t.Context())
	require.NoError(t, err)
	require.False(t, first)
	// When: expire, fail, then retry without retaining the old denial.
	now = now.Add(5*time.Minute + time.Second)
	failed, refreshErr := profile.CanReadSecrets(t.Context())
	recovered, recoveryErr := profile.CanReadSecrets(t.Context())
	// Then.
	require.False(t, failed)
	require.Error(t, refreshErr)
	require.NoError(t, recoveryErr)
	require.True(t, recovered)
	require.Equal(t, 3, reads)
}

func TestProfileSecretPermissionsCacheFollowsCredential(t *testing.T) {
	// Given: one profile changes its explicit key between calls.
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		reads++
		if req.Header.Get("Authorization") == "Bearer static-key" {
			_, _ = io.WriteString(w, `{"project_permissions":[]}`)
		} else {
			assert.Equal(t, "Bearer replacement-key", req.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"project_permissions":["read:secrets"]}`)
		}
	}))
	defer server.Close()
	a := profileApp(t, server.URL)
	profile := NewProfile(a)
	first, err := profile.CanReadSecrets(t.Context())
	require.NoError(t, err)
	require.False(t, first)
	// When.
	a.ReplaceCredentialResolver("flag", func(context.Context) (string, error) { return "replacement-key", nil })
	second, err := profile.CanReadSecrets(t.Context())
	// Then: a cached absence for the first credential cannot skip the second's checks.
	require.NoError(t, err)
	require.True(t, second)
	require.Equal(t, 2, reads)
}
