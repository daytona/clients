// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestABurstOfAnswersCostsNoScanOfEverySubscriptionPerFrame(t *testing.T) {
	// Given: one session with n subscribed ids, every subscribe gone out, and
	// no clock movement (no sweep, reconcile or refusal is due).
	const n = 20000
	f := newFixture(t, 0)
	// The manual clock records every timer the loop arms (one per pass) in a
	// bounded channel: drain it, since this test makes many passes.
	drained := make(chan struct{})
	t.Cleanup(func() { close(drained) })
	go func() {
		for {
			select {
			case <-f.clock.armed:
			case <-drained:
				return
			}
		}
	}()
	channels := make([]<-chan Update, n)
	for index := range n {
		ch, release := f.hub.Watch(t.Context(), "sb"+strconv.Itoa(index), "a")
		t.Cleanup(release)
		channels[index] = ch
	}
	p := receive(t, f.accepted)
	f.clock.advance(flushDelay)
	for subscribed := 0; subscribed < n; {
		subscribed += len(nextFrame(t, p, "subscribe").IDs)
	}
	visits := func() int {
		f.hub.mu.Lock()
		defer f.hub.mu.Unlock()
		return f.hub.regions[endpointKey{value: "a"}].visits
	}
	before := visits()

	// When: the server answers every id, one frame each (one loop pass each).
	for index := range n {
		send(t, p, `{"type":"snapshot","id":"sb`+strconv.Itoa(index)+`","status":"running","version":1}`)
	}
	for _, ch := range channels {
		receive(t, ch)
	}

	// Then: the passes visited O(n) entries in all, not n per pass.
	t.Logf("%d answers visited %d entries", n, visits()-before)
	require.LessOrEqual(t, visits()-before, 10*n)
}
