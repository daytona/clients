// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedKeyLookupBudgetSharesIPv6Prefix(t *testing.T) {
	for _, addresses := range [][2]string{{"203.0.113.1", "::ffff:203.0.113.1"}, {"2001:db8:1::1", "2001:db8:1::99"}} {
		t.Run(addresses[0], func(t *testing.T) {
			// Given: one caller exhausted its burst with distinct unknown keys.
			clock := newAuthClock()
			var calls atomic.Int32
			a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(401) })
			for i := range 120 {
				_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: fmt.Sprintf("dtn_junk_%d", i), Caller: netip.MustParseAddr(addresses[0])})
				authStatus(t, err, 401)
			}
			// When.
			_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_next", Caller: netip.MustParseAddr(addresses[1])})
			// Then.
			authStatus(t, err, 429)
			require.Equal(t, int32(120), calls.Load())
			clock.add(time.Second)
			_, _, err = a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_next", Caller: netip.MustParseAddr(addresses[1])})
			authStatus(t, err, 401)
			require.Equal(t, int32(121), calls.Load())
		})
	}
}

func TestHostedKeyRecentlyValidSurvivesJunkCacheEviction(t *testing.T) {
	// Given: a valid key is thirty minutes old; junk evicts all check entries.
	clock := newAuthClock()
	var good atomic.Int32
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer dtn_working" {
			good.Add(1)
			keyReply(w, `[]`)
			return
		}
		w.WriteHeader(401)
	})
	caller := netip.MustParseAddr("203.0.113.1")
	_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_working", Caller: caller})
	require.NoError(t, err)
	clock.add(30 * time.Minute)
	for i := range 10001 {
		address := netip.AddrFrom4([4]byte{198, 51, byte(i / 100), 1})
		_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: fmt.Sprintf("dtn_eviction_%d", i), Caller: address})
		authStatus(t, err, 401)
	}
	for i := range 120 {
		_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: fmt.Sprintf("dtn_budget_%d", i), Caller: caller})
		authStatus(t, err, 401)
	}
	// When.
	_, _, err = a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_working", Caller: caller})
	// Then.
	require.NoError(t, err)
	require.Equal(t, int32(2), good.Load())
	require.LessOrEqual(t, a.keys.checks.order.Len(), 10000)
	require.LessOrEqual(t, a.keys.recent.order.Len(), 100000)
}

// holdLookups starts count unknown-key lookups from caller and returns once
// all of them wait at the API; closing release lets them finish.
func holdLookups(t *testing.T, a *Authenticator, entered <-chan struct{}, caller string, count int, wg *sync.WaitGroup) {
	t.Helper()
	for i := range count {
		wg.Go(func() {
			bearer := fmt.Sprintf("dtn_wait_%s_%d", strings.ReplaceAll(caller, ".", "_"), i)
			_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer, Caller: netip.MustParseAddr(caller)})
			if err == nil {
				t.Error("unexpected authentication success")
			}
		})
	}
	for range count {
		<-entered
	}
}

func TestHostedKeyUnknownLookupsHaveProcessConcurrencyBound(t *testing.T) {
	// Given: eight callers each hold eight unknown-key lookups, 64 in all.
	entered := make(chan struct{}, 64)
	release := make(chan struct{})
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(401)
	})
	var wg sync.WaitGroup
	for caller := range 8 {
		holdLookups(t, a, entered, fmt.Sprintf("203.0.113.%d", caller+1), 8, &wg)
	}
	// When.
	_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_overflow", Caller: netip.MustParseAddr("203.0.113.100")})
	// Then.
	authStatus(t, err, 429)
	close(release)
	wg.Wait()
}

func TestHostedKeyUnknownLookupsHavePerCallerConcurrencyBound(t *testing.T) {
	// Given: one caller holds eight unknown-key lookups in flight.
	entered := make(chan struct{}, 9)
	release := make(chan struct{})
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(401)
	})
	var wg sync.WaitGroup
	holdLookups(t, a, entered, "203.0.113.1", 8, &wg)
	// When: the same caller tries a ninth, and another caller its first.
	_, _, flooded := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_ninth", Caller: netip.MustParseAddr("203.0.113.1")})
	other := make(chan error, 1)
	go func() {
		_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_other", Caller: netip.MustParseAddr("203.0.113.2")})
		other <- err
	}()
	<-entered
	close(release)
	// Then: the flooding caller is refused; the other caller reaches the API.
	authStatus(t, flooded, 429)
	authStatus(t, <-other, 401)
	wg.Wait()
}
