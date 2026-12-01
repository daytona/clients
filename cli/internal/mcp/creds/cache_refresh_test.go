// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProfileRetriesDerivedUnauthorizedExactlyOnce(t *testing.T) {
	for _, refuseFresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "renewed", true: "still unauthorized"}[refuseFresh], func(t *testing.T) {
			// Given: the API rejects an old derived token, before dispatching a write.
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls++
				body, err := io.ReadAll(req.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, `{"name":"value"}`, string(body))
				if req.Header.Get("Authorization") == "Bearer old" || refuseFresh {
					w.WriteHeader(401)
					return
				}
				assert.Equal(t, "Bearer fresh", req.Header.Get("Authorization"))
				w.WriteHeader(204)
			}))
			defer upstream.Close()
			a := profileApp(t, upstream.URL)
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
			// When.
			err := Do(t.Context(), profile, func(client *api.Client) error {
				return client.Do(t.Context(), http.MethodPost, "/resource", nil, map[string]string{"name": "value"}, nil)
			})
			// Then: a second refusal does not start another credential retry.
			require.Equal(t, 2, calls)
			if refuseFresh {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestProfileNeverRetriesStaticKeyUnauthorized(t *testing.T) {
	// Given.
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(401) }))
	defer upstream.Close()
	profile := NewProfile(profileApp(t, upstream.URL))
	// When.
	err := Do(t.Context(), profile, func(client *api.Client) error {
		return client.Do(t.Context(), http.MethodDelete, "/resource", nil, nil, nil)
	})
	// Then.
	require.Error(t, err)
	require.Equal(t, 1, calls)
}
