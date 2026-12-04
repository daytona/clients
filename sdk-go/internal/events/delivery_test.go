// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAWatchThatHasNotTakenItsUpdatesReceivesEveryOneInOrder(t *testing.T) {
	// Given: a watch whose consumer takes nothing while the stream sends a
	// restart's snapshot and events back to back.
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"sbx","status":"stopped","version":1}`)
	send(t, p, `{"type":"event","id":"sbx","status":"booting","version":2}`)
	send(t, p, `{"type":"event","id":"sbx","status":"running","version":3}`)
	// Every frame has been dispatched once the pong to a later ping arrives.
	send(t, p, `{"type":"ping"}`)
	nextFrame(t, p, "pong")

	// When: the consumer takes them now.
	statuses := make([]string, 0, 3)
	for range 3 {
		statuses = append(statuses, receive(t, ch).Status)
	}

	// Then: none was replaced by a newer one.
	require.Equal(t, []string{"stopped", "booting", "running"}, statuses)
}

func TestAReleasedWatchDropsWhatItsConsumerHasNotTaken(t *testing.T) {
	// Given: a watch with updates its consumer has not taken (one in the
	// channel, two held behind it).
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	for _, frame := range []string{
		`{"type":"snapshot","id":"sbx","status":"stopped","version":1}`,
		`{"type":"event","id":"sbx","status":"booting","version":2}`,
		`{"type":"event","id":"sbx","status":"running","version":3}`,
	} {
		send(t, p, frame)
	}
	send(t, p, `{"type":"ping"}`)
	nextFrame(t, p, "pong")

	// When: the consumer releases it without reading.
	release()

	// Then: the channel closes after what was in it, and at most the one
	// update the backlog's forwarder was already handing over when the
	// release came (its send and the release can both be ready, and Go picks
	// either); the rest of the backlog is not delivered (and nothing leaks:
	// TestMain checks).
	var statuses []string
	for update := range ch {
		statuses = append(statuses, update.Status)
	}
	require.Contains(t, [][]string{{"stopped"}, {"stopped", "booting"}}, statuses)
}

func TestDeliveredCountsEveryUpdateHandedToTheWatch(t *testing.T) {
	// Given: a watch whose consumer takes nothing while three updates arrive
	// (one in the channel, two held behind it).
	f := newFixture(t, 0)
	ch, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	for _, frame := range []string{
		`{"type":"snapshot","id":"sbx","status":"stopped","version":1}`,
		`{"type":"event","id":"sbx","status":"booting","version":2}`,
		`{"type":"event","id":"sbx","status":"running","version":3}`,
	} {
		send(t, p, frame)
	}
	send(t, p, `{"type":"ping"}`)
	nextFrame(t, p, "pong")

	// When / Then: the count covers all three, and that many arrive.
	require.Equal(t, uint64(3), live.Delivered())
	for _, status := range []string{"stopped", "booting", "running"} {
		require.Equal(t, status, receive(t, ch).Status)
	}
	require.Equal(t, uint64(3), live.Delivered())
}

func TestDeliveredCountsAHeldReplay(t *testing.T) {
	// Given: one watch saw the id's state; a second watch joins it.
	f := newFixture(t, 0)
	first, releaseFirst := f.hub.Watch(t.Context(), "sbx", "a")
	defer releaseFirst()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":1}`)
	receive(t, first)

	// When
	second, releaseSecond, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer releaseSecond()

	// Then: the held replay is one delivered update.
	require.Equal(t, uint64(1), live.Delivered())
	require.True(t, receive(t, second).Held)
}

func TestCloseEndsAForwarderOfAWatchTheHubEndedWhoseConsumerLeft(t *testing.T) {
	// Given: a watch whose consumer neither reads nor releases, with updates
	// held behind its channel, then ended by the hub (a NOT_FOUND), so it
	// has left the session's entries while its backlog is still forwarded.
	f := newFixture(t, 0)
	_, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	for _, frame := range []string{
		`{"type":"snapshot","id":"sbx","status":"stopped","version":1}`,
		`{"type":"event","id":"sbx","status":"booting","version":2}`,
		`{"type":"error","id":"sbx","code":"NOT_FOUND","was_known":true}`,
	} {
		send(t, p, frame)
	}
	send(t, p, `{"type":"ping"}`)
	nextFrame(t, p, "pong")

	// When
	closed := make(chan struct{}, 1)
	go func() {
		f.hub.Close()
		closed <- struct{}{}
	}()

	// Then: Close abandons the backlog and returns (and nothing leaks).
	receive(t, closed)
}

func TestAnOlderSnapshotAnsweringASubscribeReplaysTheNewerStateHeldAsOfThatSubscribe(t *testing.T) {
	// Given: a watch's subscribe went out, and an event newer than the
	// snapshot that answers it arrived first (the stream leaves their order
	// open).
	f := newFixture(t, 0)
	sent := f.clock.Now()
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	f.clock.advance(time.Second)
	send(t, p, `{"type":"event","id":"sbx","status":"failed","version":2}`)
	require.Equal(t, Update{Status: "failed", At: f.clock.Now(), Version: 2}, receive(t, ch))

	// When: the older snapshot answering the subscribe arrives.
	send(t, p, `{"type":"snapshot","id":"sbx","status":"booting","version":1}`)

	// Then: one update, the newer state the hub holds (never the snapshot's
	// older one), answering that subscribe: as of its send time.
	require.Equal(t, Update{Status: "failed", At: f.clock.Now(), Version: 2, Answered: sent}, receive(t, ch))
	send(t, p, `{"type":"ping"}`)
	nextFrame(t, p, "pong")
	select {
	case extra := <-ch:
		t.Fatalf("an extra update: %+v", extra)
	default:
	}
}
