// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProfileRefreshesCachedWorkloadKeyWhenPermissionCeilingChanges(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			// Given: the cached derived key lacks a newly granted permission.
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls++
				if req.Header.Get("Authorization") == "Bearer cached" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer upstream.Close()
			a := profileApp(t, upstream.URL)
			a.CredentialSource = "profile-oidc"
			a.Profile.OrgID = "org"
			a.Profile.ProjectByOrg = map[string]string{"org": "00000000-0000-0000-0000-000000000001"}
			current := "cached"
			a.CachedWorkloadKeyFn = func(string) string { return current }
			a.WorkloadCredentialFn = func(_ context.Context, _, rejected string) (string, error) {
				require.Equal(t, "cached", rejected)
				current = "fresh"
				return current, nil
			}
			profile := NewProfile(a)
			client, err := profile.API(t.Context())
			require.NoError(t, err)
			// When.
			err = client.Do(t.Context(), method, "/probe", nil, nil, nil)
			// Then: re-exchange the refused cached key and dispatch exactly once with the fresh key.
			require.NoError(t, err)
			require.Equal(t, 2, calls)
		})
	}
}
