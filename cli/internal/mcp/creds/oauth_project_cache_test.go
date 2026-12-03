// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostedOAuthInvalidatesRejectedProjectAfterDefaultChanges(t *testing.T) {
	// Given: a request obtained a token before another refresh changed its project.
	r := newOAuthRig(t)
	provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	client, err := provider.API(t.Context())
	require.NoError(t, err)
	oauth, ok := provider.(*OAuth)
	require.True(t, ok)
	oauth.mu.Lock()
	oauth.project = Project{ID: "another-project"}
	oauth.mu.Unlock()
	// When: the original token is rejected and the default resolves back to it.
	provider.InvalidateAPI(client.Credential)
	_, err = provider.API(t.Context())
	// Then: the known-bad cached credential is not reused.
	require.NoError(t, err)
	require.Equal(t, int32(2), r.projectCalls.Load())
}

func TestHostedOAuthRechecksProjectForAnotherSourceBearer(t *testing.T) {
	// Given: an allowed source bearer populated the same identity's project.
	r := newOAuthRig(t)
	_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	r.projectStatus.Store(403)

	// When: another bearer for that identity has no effective project access.
	provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{
		Bearer: r.clientToken(map[string]any{"jti": "different-grant"}),
	})
	require.NoError(t, err)
	_, err = provider.API(t.Context())

	// Then: the new exchange's project refusal is not bypassed by the old token.
	require.Equal(t, 403, statusOf(err))
	require.Equal(t, int32(2), r.exchangeCalls.Load())
	require.Equal(t, int32(2), r.projectCalls.Load())
}

func TestHostedOAuthRefusedProjectKeepsTheBearersOrganization(t *testing.T) {
	// Given: a sign-in whose project the API refuses.
	r := newOAuthRig(t)
	r.projectStatus.Store(403)
	// When
	_, identity, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	// Then: it is authenticated (the refusal comes with each call), and its
	// identity still names the bearer's verified organization, which the
	// server's per-organization shares count it against.
	require.NoError(t, err)
	require.Equal(t, "org-one", identity.OrgID)
	require.Empty(t, identity.ProjectID)
}
