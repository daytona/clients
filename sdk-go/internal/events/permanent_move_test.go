// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAWatchMovedIntoAPermanentSessionReadsInBatches(t *testing.T) {
	// Given: the learned destination's socket is permanently unavailable,
	// while another region's existing watch has a healthy socket.
	f := newFixture(t, 0)
	connect := f.hub.config.Connect
	var mu sync.Mutex
	calls := map[string]int{}
	f.hub.config.Connect = func(ctx context.Context, region string) (Connection, error) {
		mu.Lock()
		calls[region]++
		mu.Unlock()
		if region == "unavailable" {
			return Connection{Permanent: true}, errors.New("permanent mint failure")
		}
		return connect(ctx, region)
	}
	f.hub.Learn("unavailable", "shared")
	unavailable, releaseUnavailable := f.hub.Watch(t.Context(), "first", "unavailable")
	defer releaseUnavailable()
	expectClosed(t, unavailable)
	f.hub.workers.Wait()
	moving, releaseMoving, live := f.hub.WatchWithLiveness(t.Context(), "moving", "healthy")
	defer releaseMoving()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"moving","status":"pending","version":1}`)
	receive(t, moving)
	_, changed := live.Reading()

	// When: a mutation learns that the existing watch shares the unavailable
	// endpoint, moving it into that cached permanent session.
	f.hub.Learn("healthy", "shared")
	expectClosed(t, changed)
	expectClosed(t, p.done)
	f.hub.mu.Lock()
	destination := f.hub.regions[endpointKey{value: "shared", learned: true}]
	permanent, running := destination.permanent, destination.running
	f.hub.mu.Unlock()
	f.clock.advance(2 * time.Minute)

	// Then: there must be a fallback signal (closed watch or Reading=true).
	reading, _ := live.Reading()
	closed := false
	select {
	case _, open := <-moving:
		closed = !open
	default:
	}
	require.True(t, permanent)
	require.False(t, running)
	require.True(t, reading || closed, "moved watch has neither a deciding socket nor a fallback signal")
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, calls["unavailable"])
}

func TestAMoveBeforeAPermanentSessionsWorkerExitsDoesNotMintAgain(t *testing.T) {
	// Given: drive the legitimate interleaving between failed() unlocking
	// after its permanent answer and run() acquiring the lock for its next
	// iteration. No goroutine scheduling or sleep is needed at this seam.
	f := newFixture(t, 0)
	connects := 0
	f.hub.config.Connect = func(context.Context, string) (Connection, error) {
		connects++
		return Connection{Permanent: true}, errors.New("permanent mint failure")
	}
	f.hub.mu.Lock()
	target := f.hub.session(endpointKey{value: "shared", learned: true}, "unavailable")
	source := f.hub.session(endpointKey{value: "healthy"}, "healthy")
	original := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: target}
	moving := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: source}
	target.entries["original"] = &entry[Update]{listeners: map[*listener[Update]]struct{}{original: {}}}
	source.entries["moving"] = &entry[Update]{listeners: map[*listener[Update]]struct{}{moving: {}}}
	target.running = true
	f.hub.mu.Unlock()
	connection, err := target.connect()
	f.hub.mu.Lock()
	target.failed(connection, err)

	// When: another goroutine's Learn/move acquires the lock before run's next
	// iteration. start() sees the still-running worker and launches nothing.
	source.move("moving", target)
	f.hub.mu.Unlock()
	target.run()

	// Then: a permanent session does not mint again, and the moved watch is
	// released to read in batches.
	require.Equal(t, 1, connects, "moving a watch before the permanent worker exits must not remint")
	require.Empty(t, target.entries)
}

func TestAMoveWakesAWatchWaitingForItsNextSubscribe(t *testing.T) {
	// Given: a watch whose first subscribe went out, waiting for the next
	// one (SentAt); the session a learned endpoint moves it to cannot
	// connect yet (its dial hangs).
	f := newFixture(t, 0)
	connect := f.hub.config.Connect
	var mu sync.Mutex
	connects := 0
	f.hub.config.Connect = func(ctx context.Context, region string) (Connection, error) {
		mu.Lock()
		connects++
		first := connects == 1
		mu.Unlock()
		if first {
			return connect(ctx, region)
		}
		<-ctx.Done()
		return Connection{}, ctx.Err()
	}
	_, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	f.hub.Learn("a", "old")
	require.Eventually(t, func() bool { sent, _ := live.SentAt(); return !sent.IsZero() }, 5*time.Second, time.Millisecond)
	_, next := live.SentAt()

	// When: routing moves the watch to the new session.
	f.hub.Learn("a", "new")

	// Then: the waiter wakes at once (it learns of the move), rather than
	// when the new session's subscribe goes out.
	select {
	case <-next:
	default:
		t.Fatal("a move left the waiter blocked on the next subscribe")
	}
}
