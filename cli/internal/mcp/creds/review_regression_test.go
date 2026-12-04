// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProfileSandboxRefreshesRejectedMintCredential(t *testing.T) {
	// Given: reads accept the current token, but the access-token POST rejects it.
	var mints atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
		case "/sandboxes/s1/access-token":
			mints.Add(1)
			if req.Header.Get("Authorization") == "Bearer old" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			assert.Equal(t, "Bearer fresh", req.Header.Get("Authorization"))
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	a := profileApp(t, upstream.URL)
	a.CredentialSource = "profile-oidc"
	a.Profile.OrgID = "org"
	a.Profile.ProjectByOrg = map[string]string{"org": "00000000-0000-0000-0000-000000000001"}
	a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) { return "fresh", nil }
	current := "old"
	a.PlatformTokenFn = func(_ context.Context, _, rejected string) (string, bool, error) {
		if rejected == "old" {
			current = "fresh"
		}
		return current, true, nil
	}
	profile := NewProfile(a)
	// When.
	access, err := profile.Sandbox(t.Context(), "s1")
	// Then.
	require.NoError(t, err)
	require.Equal(t, "sandbox", access.Token)
	require.Equal(t, int32(2), mints.Load())
}

func TestHostedOAuthAcceptsSigningKeyWithVerifyAmongOperations(t *testing.T) {
	// Given: a real issuer key supports verification alongside signing.
	r := newOAuthRig(t)
	r.a.options.OAuthTransport = authRoundTrip(func(req *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil || !strings.HasSuffix(req.URL.Path, "/oauth2/jwks") {
			return resp, err
		}
		defer resp.Body.Close()
		var body struct {
			Keys []oauthJWK `json:"keys"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			return nil, err
		}
		for i := range body.Keys {
			body.Keys[i].KeyOps = []string{"sign", "verify"}
		}
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(strings.NewReader(string(data)))
		resp.ContentLength = int64(len(data))
		return resp, nil
	})
	// When.
	_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	// Then.
	require.NoError(t, err)
}

func TestExpiredHostedKeyReturnsToCallerBudget(t *testing.T) {
	// Given: a formerly valid key now has a server-reported expiry in the past.
	clock := newAuthClock()
	var calls atomic.Int32
	expired := clock.now().Add(-time.Second).Format(time.RFC3339)
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = fmt.Fprintf(w, `{"id":%q,"project_id":%q,"project_permissions":[],"context":{"org_id":%q},"expires_at":%q}`,
			testProject, testProject, testOrg, expired)
	})
	token := "dtn_" + "expired-fixture"
	hash := sha256.Sum256([]byte(token))
	a.keys.recent.Set(hash, recentlyValidKey{}, clock.now().Add(time.Hour))
	caller := netip.MustParseAddr("198.51.100.2")
	a.keys.budget.buckets.Set(netip.PrefixFrom(caller, 32), lookupBucket{at: clock.now()}, clock.now().Add(time.Hour))
	_, err := a.keys.check(t.Context(), token, caller)
	authStatus(t, err, http.StatusUnauthorized)
	// When: admission is repeated from a caller with no remaining lookup budget.
	_, err = a.keys.check(t.Context(), token, caller)
	// Then.
	authStatus(t, err, http.StatusTooManyRequests)
	require.Equal(t, int32(1), calls.Load())
}

func TestProfileDoNeverReplaysWriteUnauthorized(t *testing.T) {
	// Given: a side-effecting request whose transport refuses automatic retries.
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer upstream.Close()
	a := profileApp(t, upstream.URL)
	a.CredentialSource = "profile-oidc"
	a.Profile.OrgID = "org"
	a.Profile.ProjectByOrg = map[string]string{"org": "00000000-0000-0000-0000-000000000001"}
	current := "old"
	a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) { return "fresh", nil }
	a.PlatformTokenFn = func(_ context.Context, _, rejected string) (string, bool, error) {
		if rejected == "old" {
			current = "fresh"
		}
		return current, true, nil
	}
	profile := NewProfile(a)
	// When.
	err := Do(t.Context(), profile, func(client *api.Client) error {
		return client.Do(t.Context(), http.MethodPost, "/resource", nil, nil, nil)
	})
	// Then.
	require.True(t, Unauthorized(err))
	require.Equal(t, int32(1), calls.Load())
}

func TestHostedOAuthSandboxRetriesMintOnlyOnce(t *testing.T) {
	for _, refusals := range []int32{1, 2} {
		t.Run(fmt.Sprint(refusals), func(t *testing.T) {
			// Given: the read-only OAuth transport leaves POST refusal handling to the mint.
			r := newOAuthRig(t)
			var attempts atomic.Int32
			r.a.options.APITransport = func(string) http.RoundTripper {
				return authRoundTrip(func(req *http.Request) (*http.Response, error) {
					if strings.HasSuffix(req.URL.Path, "/access-token") && attempts.Add(1) <= refusals {
						if req.Body != nil {
							req.Body.Close()
						}
						return &http.Response{StatusCode: http.StatusUnauthorized, Header: make(http.Header),
							Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
					}
					return http.DefaultTransport.RoundTrip(req)
				})
			}
			provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
			require.NoError(t, err)
			// When.
			access, err := provider.Sandbox(t.Context(), "s1")
			// Then: one rejection is recovered; a second is returned without a third mint.
			if refusals == 1 {
				require.NoError(t, err)
				require.NotEmpty(t, access.Token)
			} else {
				require.True(t, Unauthorized(err))
			}
			require.Equal(t, int32(2), attempts.Load())
			require.Equal(t, int32(2), r.projectCalls.Load())
		})
	}
}
