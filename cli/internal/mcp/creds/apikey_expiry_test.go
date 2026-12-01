// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"fmt"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedKeyCacheHonorsServerExpiry(t *testing.T) {
	for _, lifetime := range []time.Duration{-time.Second, time.Minute} {
		t.Run(lifetime.String(), func(t *testing.T) {
			// Given: the server declares a key expiry shorter than the check TTL.
			clock := newAuthClock()
			expires := clock.now().Add(lifetime)
			var calls atomic.Int32
			a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				_, _ = fmt.Fprintf(w, `{"id":%q,"project_id":%q,"context":{"org_id":%q},"project_permissions":[],"expires_at":%q}`,
					testKeyID, testProject, testOrg, expires.Format(time.RFC3339))
			})
			request := AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")}
			_, _, err := a.Authenticate(t.Context(), request)
			if lifetime > 0 {
				require.NoError(t, err)
				clock.add(lifetime)
			}
			// When.
			_, _, err = a.Authenticate(t.Context(), request)
			// Then: an expired positive response is refused, never cached for five minutes.
			authStatus(t, err, http.StatusUnauthorized)
			require.Equal(t, int32(2), calls.Load())
		})
	}
}
