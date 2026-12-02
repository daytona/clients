// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/require"
)

func TestHostedOAuthNeverReplaysWritesOnUnauthorized(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			// Given: an authenticated client whose next API call is rejected.
			r := newOAuthRig(t)
			provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
			require.NoError(t, err)
			r.probeRejects.Store(1)

			// When: sending a write, including a replayable JSON request body.
			err = Do(t.Context(), provider, func(client *api.Client) error {
				return client.Do(t.Context(), method, "/probe", nil, struct{}{}, nil)
			})

			// Then: the original rejection is returned without resubmission,
			// and the rejected project token is dropped: the next call
			// exchanges a new one.
			require.True(t, Unauthorized(err), "error: %v", err)
			require.Equal(t, int32(1), r.probeCalls.Load())
			require.Equal(t, int32(1), r.projectCalls.Load())
			require.NoError(t, Do(t.Context(), provider, func(client *api.Client) error {
				return client.Do(t.Context(), http.MethodGet, "/probe", nil, nil, nil)
			}))
			require.Equal(t, int32(2), r.projectCalls.Load())
		})
	}
}

func TestProfileNeverReplaysWritesOnUnauthorized(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			// Given: a saved sign-in can refresh a refused derived credential.
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer upstream.Close()
			a := profileApp(t, upstream.URL)
			a.CredentialSource = "profile-oidc"
			a.Profile.OrgID = "org"
			a.Profile.ProjectByOrg = map[string]string{"org": "00000000-0000-0000-0000-000000000001"}
			a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) { return "fresh", nil }
			a.PlatformTokenFn = func(_ context.Context, _, rejected string) (string, bool, error) {
				if rejected != "" {
					return "fresh", true, nil
				}
				return "old", true, nil
			}
			profile := NewProfile(a)

			// When: sending a write with a replayable JSON request body.
			err := Do(t.Context(), profile, func(client *api.Client) error {
				return client.Do(t.Context(), method, "/resource", nil, struct{}{}, nil)
			})

			// Then: even a renewable credential cannot cause write replay, and
			// the rejected one is dropped.
			require.True(t, Unauthorized(err), "error: %v", err)
			require.Equal(t, 1, calls)
			client, err := profile.API(t.Context())
			require.NoError(t, err)
			require.Equal(t, "fresh", client.Credential)
		})
	}
}
