// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedForgetIsSandboxLocalDuringInflightMint(t *testing.T) {
	for _, forgotten := range []string{"s1", "unrelated"} {
		t.Run(forgotten, func(t *testing.T) {
			// Given: an authenticated key has a mint in flight.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			started, finish := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(finish) })
			var mints, reads atomic.Int32
			auth, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api-keys/current":
					keyReply(w, `[]`)
				case "/sandboxes/s1":
					fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy-%d.example.test"}`, reads.Add(1))
				case "/sandboxes/s1/access-token":
					n := mints.Add(1)
					if n == 1 {
						close(started)
						select {
						case <-finish:
						case <-r.Context().Done():
							return
						}
					}
					fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`, n, time.Now().Add(time.Hour).Format(time.RFC3339))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			})
			defer release()
			provider, _, err := auth.Authenticate(ctx, AuthenticationRequest{Bearer: "dtn_fixture", Caller: netip.MustParseAddr("203.0.113.1")})
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() {
				_, err := provider.Sandbox(ctx, "s1")
				done <- err
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("mint did not start")
			}
			// When: a lifecycle operation invalidates a sandbox during the mint.
			provider.ForgetSandbox(forgotten)
			var refreshed SandboxAccess
			if forgotten == "s1" {
				refreshed, err = provider.Sandbox(ctx, "s1")
				require.NoError(t, err)
			}
			release()
			require.NoError(t, <-done)
			access, err := provider.Sandbox(ctx, "s1")
			// Then: stale work never restores the target, unrelated work caches.
			require.NoError(t, err)
			if forgotten == "s1" {
				require.Equal(t, refreshed.Token, access.Token)
				require.Equal(t, "sandbox-2", access.Token)
				require.Equal(t, "https://proxy-2.example.test/s1", access.URL)
				require.EqualValues(t, 2, mints.Load())
			} else {
				require.Equal(t, "sandbox-1", access.Token)
				require.EqualValues(t, 1, mints.Load())
			}
		})
	}
}
