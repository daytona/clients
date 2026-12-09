// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func profileApp(t *testing.T, apiURL string) *app.App {
	t.Helper()
	directory := t.TempDir()
	a, err := app.Load(app.Globals{APIURL: apiURL, APIKey: "static-key", APIKeySet: true}, io.Discard, io.Discard, func(key string) string {
		if key == "DAYTONA_CONFIG_DIR" {
			return directory
		}
		return ""
	})
	require.NoError(t, err)
	return a
}

func TestProfileReturnsFreshClientsAndStaticCredential(t *testing.T) {
	// Given.
	profile := NewProfile(profileApp(t, "https://api.example.test"))
	// When.
	first, err := profile.API(t.Context())
	require.NoError(t, err)
	second, err := profile.API(t.Context())
	// Then.
	require.NoError(t, err)
	require.NotSame(t, first, second)
	require.Equal(t, "static-key", second.Credential)
	require.Nil(t, second.OnUnauthorized)
	require.Equal(t, "mcp", second.Source)
	require.Equal(t, KindAPIKey, profile.Kind())
}

func TestProfileSandboxMintsLeastPrivilegeAndSharesConcurrentMint(t *testing.T) {
	// Given.
	var mu sync.Mutex
	mints := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","region_id":"r","toolbox_proxy_url":"https://proxy.example.test/toolbox"}`)
		case "/sandboxes/s1/access-token":
			body, err := io.ReadAll(req.Body)
			assert.NoError(t, err)
			assert.JSONEq(t, `{"operations":["toolbox:exec","toolbox:fs"],"ports":[]}`, string(body))
			assert.Equal(t, "Bearer static-key", req.Header.Get("Authorization"))
			mu.Lock()
			mints++
			mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-token","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			t.Errorf("unexpected %s", req.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	profile := NewProfile(profileApp(t, server.URL))
	// When.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			access, err := profile.Sandbox(t.Context(), "s1")
			assert.NoError(t, err)
			assert.Equal(t, "sandbox-token", access.Token)
			assert.Equal(t, "https://proxy.example.test/toolbox/s1", access.URL)
		})
	}
	wg.Wait()
	// Then.
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, mints)
}

func TestProfileRefreshesShortProjectTokenBeforeSandboxMint(t *testing.T) {
	// Given.
	jwt := func(exp time.Time) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix()))) + ".signature"
	}
	old, fresh := jwt(time.Now().Add(120*time.Second)), jwt(time.Now().Add(5*time.Minute))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
		case "/sandboxes/s1/access-token":
			assert.Equal(t, "Bearer "+fresh, req.Header.Get("Authorization"))
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	a := profileApp(t, server.URL)
	// Replace the explicit credential with the same hooks auth installs.
	a.CredentialSource = "profile-oidc"
	a.Profile.OrgID = "org"
	a.Profile.ProjectByOrg = map[string]string{"org": "00000000-0000-0000-0000-000000000001"}
	a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) { return fresh, nil }
	current := old
	refreshes := 0
	a.PlatformTokenFn = func(_ context.Context, _, rejected string) (string, bool, error) {
		if rejected == old {
			current = fresh
			refreshes++
		}
		return current, true, nil
	}
	profile := NewProfile(a)
	// When.
	access, err := profile.Sandbox(t.Context(), "s1")
	// Then.
	require.NoError(t, err)
	require.Equal(t, 1, refreshes)
	require.WithinDuration(t, TokenExpiry(fresh), access.ExpiresAt, time.Second)
}

func TestProfileSandboxRefusesACancelledCallEvenWithACachedToken(t *testing.T) {
	// Given: a sandbox token minted and cached by an earlier call.
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	profile := NewProfile(profileApp(t, server.URL))
	_, err := profile.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	sent := requests.Load()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// When.
	_, err = profile.Sandbox(ctx, "s1")
	// Then: the cancelled call gets its error, and no request.
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, sent, requests.Load())
}

func TestProfileRefusesSandboxTokenOutlivingAnExpiredCredential(t *testing.T) {
	// Given: a sign-in credential that has just expired, which the API still
	// accepted for the mint.
	jwt := func(exp time.Time) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix()))) + ".signature"
	}
	expired := jwt(time.Now().Add(-time.Second))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	a := profileApp(t, server.URL)
	a.CredentialSource = "profile-oidc"
	a.Profile.OrgID = "org"
	a.Profile.ProjectByOrg = map[string]string{"org": "00000000-0000-0000-0000-000000000001"}
	a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) { return expired, nil }
	a.PlatformTokenFn = func(context.Context, string, string) (string, bool, error) { return expired, true, nil }
	profile := NewProfile(a)
	// When.
	_, err := profile.Sandbox(t.Context(), "s1")
	// Then: no sandbox token is handed out past the credential's expiry.
	require.ErrorIs(t, err, errAccess)
}
