// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"testing"

	"github.com/stretchr/testify/require"
)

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
