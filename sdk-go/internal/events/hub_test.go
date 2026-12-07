// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWatchDeliversLatestStateWhenFramesArrive(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "region-a")
	defer release()
	p := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "sbx"}}, subscriptions(t, nextFrame(t, p, "subscribe")))

	// When
	send(t, p, `{"type":"snapshot","id":"sbx","status":"failed","version":3,"error":"boot failed"}`)

	// Then: the snapshot answers the subscribe sent when the watch registered.
	require.Equal(t, Update{Status: "failed", Reason: "boot failed", At: f.clock.Now(), Answered: f.clock.Now(), Version: 3}, receive(t, ch))
}

func TestFramesSkipUnknownAndMalformedWhenFollowedByValidState(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")

	// When
	for _, payload := range []string{
		`not json`, `null`, `[]`, `{"type":"future","version":{}}`, `{"type":"event","id":"sbx"}`,
		`{"type":"event","id":"sbx","version":null}`, `{"type":"error","id":"sbx","code":"FUTURE"}`,
		`{"type":"event","id":"another","status":"deleted","version":10}`,
		`{"type":"snapshot","id":"sbx","status":"future-state","version":1}`,
	} {
		send(t, p, payload)
	}

	// Then
	require.Equal(t, "future-state", receive(t, ch).Status)
}

func TestVersionsDiscardOlderWhenEqualVersionSnapshotArrives(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"event","id":"sbx","status":"running","version":5}`)
	require.Equal(t, "running", receive(t, ch).Status)

	// When
	send(t, p, `{"type":"snapshot","id":"sbx","status":"pending","version":3}`)
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":5}`)

	// Then
	require.Equal(t, "running", receive(t, ch).Status)
}

func TestWatchSharesSocketAndCacheWhenSameIDIsWatched(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	first, releaseFirst := f.hub.Watch(t.Context(), "sbx", "a")
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":2}`)
	require.False(t, receive(t, first).Held)

	// When
	second, releaseSecond := f.hub.Watch(t.Context(), "sbx", "a")
	defer releaseSecond()
	releaseFirst()

	// Then: the cached state is replayed marked held; a later frame is not.
	replayed := receive(t, second)
	require.Equal(t, "running", replayed.Status)
	require.True(t, replayed.Held)
	send(t, p, `{"type":"event","id":"sbx","status":"stopped","version":3}`)
	live := receive(t, second)
	require.Equal(t, "stopped", live.Status)
	require.False(t, live.Held)
}

func TestWatchUnsubscribesWhenContextCancelled(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch, release := f.hub.Watch(ctx, "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")

	// When
	cancel()
	expectClosed(t, ch)
	// Closing the listener precedes scheduling its unsubscribe. Wait for the
	// flush timer so advancing fake time cannot race scheduling or arming it.
	awaitTimer(t, f.clock, f.clock.Now().Add(flushDelay))
	f.clock.advance(flushDelay)

	// Then
	unsub := nextFrame(t, p, "unsubscribe")
	require.JSONEq(t, `"sbx"`, string(unsub.IDs[0]))
}

func TestCloseJoinsSocketsWhenMultipleRegionsActive(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	a, _ := f.hub.Watch(t.Context(), "a", "first")
	b, _ := f.hub.Watch(t.Context(), "b", "second")
	first, second := receive(t, f.accepted), receive(t, f.accepted)
	nextFrame(t, first, "subscribe")
	nextFrame(t, second, "subscribe")

	// When
	f.hub.Close()

	// Then
	expectClosed(t, a)
	expectClosed(t, b)
	expectClosed(t, first.done)
	expectClosed(t, second.done)
	ch, release := f.hub.Watch(t.Context(), "new", "a")
	release()
	require.Nil(t, ch)
}

func TestIdleCloseClosesSocketWhenLastWatchReleased(t *testing.T) {
	// Given
	f := newFixture(t, 10*time.Second)
	_, release := f.hub.Watch(t.Context(), "sbx", "a")
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")

	// When
	release()
	f.clock.advance(10 * time.Second)

	// Then
	expectClosed(t, p.done)
}

func TestWatchFallsBackWhenIDErrorArrives(t *testing.T) {
	for _, code := range []string{"NOT_FOUND", "MALFORMED"} {
		t.Run(code, func(t *testing.T) {
			// Given
			f := newFixture(t, 0)
			ch, release := f.hub.Watch(t.Context(), "sbx", "a")
			defer release()
			p := receive(t, f.accepted)
			nextFrame(t, p, "subscribe")

			// When
			send(t, p, `{"type":"error","id":"sbx","code":"`+code+`","was_known":false}`)

			// Then
			expectClosed(t, ch)
		})
	}
}

func TestAnEqualVersionCorrectionIsAppliedWhileASnapshotIsPending(t *testing.T) {
	// Given: failed@7 is held, and a re-subscribe of the id went out, so its
	// snapshot is pending.
	f := newFixture(t, 0)
	ch, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"sbx","status":"failed","version":7}`)
	require.Equal(t, "failed", receive(t, ch).Status)
	live.Resubscribe(0)
	f.clock.advance(time.Second)
	nextFrame(t, p, "subscribe")

	// When: an event corrects the status at the same version.
	send(t, p, `{"type":"event","id":"sbx","status":"running","version":7}`)

	// Then: the correction reaches the watch (only a lower version is
	// dropped while the snapshot is pending).
	require.Equal(t, "running", receive(t, ch).Status)
}
