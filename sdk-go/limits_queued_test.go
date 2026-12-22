// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountLimits_readsTheQueuedSandboxes(t *testing.T) {
	for name, test := range map[string]struct {
		queued  any
		sent    bool
		want    *UsageLimit
		invalid bool
	}{
		"absent":  {sent: false},
		"present": {queued: map[string]any{"limit": nil, "usage": 3}, sent: true, want: &UsageLimit{Usage: 3}},
		"null":    {queued: nil, sent: true, invalid: true},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			body := accountLimitsFixture()
			sandboxes := map[string]any{"concurrent": accountUsageFixture(), "total": accountUsageFixture()}
			if test.sent {
				sandboxes["queued"] = test.queued
			}
			body["sandboxes"] = sandboxes
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /orgs/org-id/limits": jsonHandler(t, body)})
			// When
			result, err := newTestClient(t, fake.Server).Limits(t.Context(), &GetLimitsOptions{OrganizationID: "org-id"})
			// Then
			if test.invalid {
				require.ErrorIs(t, err, ErrBadRequest)
				return
			}
			require.NoError(t, err)
			require.Equal(t, test.want, result.Sandboxes.Queued)
		})
	}
}
