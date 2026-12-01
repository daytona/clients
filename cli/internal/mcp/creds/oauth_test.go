// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/require"
)

func TestHostedOAuthCachesExchangeAndReturnsFreshClients(t *testing.T) {
	// Given.
	r := newOAuthRig(t)
	bearer := r.clientToken(nil)
	// When: independent HTTP admissions use one verified identity.
	first, identity, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
	require.NoError(t, err)
	second, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer, Project: testProject})
	require.NoError(t, err)
	one, err := first.API(t.Context())
	require.NoError(t, err)
	two, err := second.API(t.Context())
	// Then.
	require.NoError(t, err)
	require.NotSame(t, one, two)
	require.Nil(t, one.OnUnauthorized)
	require.Equal(t, one.Credential, two.Credential)
	require.Equal(t, testProject, identity.ProjectID)
	require.Equal(t, testOrg, identity.OrgID)
	require.Equal(t, "user-one", identity.ID)
	require.Equal(t, int32(1), r.exchangeCalls.Load())
	require.Equal(t, int32(1), r.projectCalls.Load())
}

func TestHostedOAuthRefusesRevokedConsentAtOriginalExchangeDeadline(t *testing.T) {
	// Given: long-lived project tokens must not extend the original exchange.
	r := newOAuthRig(t)
	r.projectLifetime = time.Hour
	bearer := r.clientToken(nil)
	first, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
	require.NoError(t, err)
	_, err = first.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	r.exchangeStatus.Store(400)
	r.clock.add(299 * time.Second)
	second, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer, Project: testKeyID})
	require.NoError(t, err)
	access, err := second.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	require.WithinDuration(t, r.clock.now().Add(time.Second), access.ExpiresAt, time.Millisecond)
	r.clock.add(2 * time.Second)
	// When: either old provider requests its cached project or sandbox token.
	for _, provider := range []Credentials{first, second} {
		_, err = provider.API(t.Context())
		authStatus(t, err, 401)
		_, err = provider.Sandbox(t.Context(), "s1")
		authStatus(t, err, 401)
	}
	// Then: no late derived credential was reused or newly minted.
	require.Equal(t, int32(2), r.projectCalls.Load())
	require.Equal(t, int32(2), r.mintCalls.Load())
}

func TestHostedOAuthAPIProjectRefusalRemainsToolError(t *testing.T) {
	for _, status := range []int{403, 404} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			// Given.
			r := newOAuthRig(t)
			r.projectStatus.Store(int32(status))
			// When.
			provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil), Project: testProject})
			// Then: authenticated MCP admission; tools see the API's typed refusal.
			require.NoError(t, err)
			_, err = provider.API(t.Context())
			var upstream *api.APIError
			require.ErrorAs(t, err, &upstream)
			require.Equal(t, status, upstream.Status)
			require.Equal(t, "NOT_FOUND", upstream.Code)
			require.Equal(t, "API", upstream.Source)
		})
	}
}

func TestHostedOAuthRetriesOnlyOneDerivedAPIFailure(t *testing.T) {
	for _, rejections := range []int32{1, 2} {
		t.Run(http.StatusText(int(rejections)), func(t *testing.T) {
			// Given.
			r := newOAuthRig(t)
			provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
			require.NoError(t, err)
			r.probeRejects.Store(rejections)
			// When.
			err = Do(t.Context(), provider, func(client *api.Client) error {
				return client.Do(t.Context(), http.MethodPost, "/probe", nil, struct{}{}, nil)
			})
			// Then.
			if rejections == 1 {
				require.NoError(t, err)
			} else {
				require.True(t, Unauthorized(err))
			}
			require.Equal(t, int32(2), r.probeCalls.Load())
			require.Equal(t, int32(2), r.projectCalls.Load())
		})
	}
}

func TestHostedOAuthCachesAreIsolatedByIdentity(t *testing.T) {
	// Given: each dimension must isolate derived credentials.
	r := newOAuthRig(t)
	var tokens []string
	for _, changes := range []map[string]any{nil, {"sub": "user-two"}, {"client_id": "client-two"}, {"org_id": "org-two"}} {
		provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(changes)})
		require.NoError(t, err)
		access, err := provider.Sandbox(t.Context(), "s1")
		require.NoError(t, err)
		tokens = append(tokens, access.Token)
	}
	// When: the original identity returns on another HTTP request.
	provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	access, err := provider.Sandbox(t.Context(), "s1")
	// Then.
	require.NoError(t, err)
	require.Equal(t, tokens[0], access.Token)
	require.Len(t, map[string]bool{tokens[0]: true, tokens[1]: true, tokens[2]: true, tokens[3]: true}, 4)
	require.Equal(t, int32(4), r.mintCalls.Load())
}

func TestHostedOAuthConcurrentSandboxRequestsShareMint(t *testing.T) {
	// Given.
	r := newOAuthRig(t)
	bearer := r.clientToken(nil)
	// When.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := provider.Sandbox(t.Context(), "s1"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	// Then.
	require.Equal(t, int32(1), r.exchangeCalls.Load())
	require.Equal(t, int32(1), r.projectCalls.Load())
	require.Equal(t, int32(1), r.mintCalls.Load())
}
