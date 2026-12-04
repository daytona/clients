// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLearnSharesRegionalSocketWhenDestinationMatches(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	f.hub.Learn("a", "destination")
	f.hub.Learn("b", "destination")
	first, releaseA := f.hub.Watch(t.Context(), "first", "a")
	defer releaseA()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")

	// When
	second, releaseB := f.hub.Watch(t.Context(), "second", "b")
	defer releaseB()
	f.clock.advance(flushDelay)

	// Then
	require.Equal(t, []subscription{{ID: "second"}}, subscriptions(t, nextFrame(t, p, "subscribe")))
	send(t, p, `{"type":"snapshot","id":"first","status":"running","version":1}`)
	send(t, p, `{"type":"snapshot","id":"second","status":"paused","version":1}`)
	require.Equal(t, "running", receive(t, first).Status)
	require.Equal(t, "paused", receive(t, second).Status)
}

func TestNotFoundRetriesRegionWhenLearnedDestinationIsStale(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	f.hub.Learn("a", "destination")
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")

	// When
	send(t, p, `{"type":"error","id":"sbx","code":"NOT_FOUND","was_known":true}`)
	retry := receive(t, f.accepted)
	nextFrame(t, retry, "subscribe")
	send(t, retry, `{"type":"snapshot","id":"sbx","status":"running","version":2}`)

	// Then
	require.Equal(t, "running", receive(t, ch).Status)
	release()
	expectClosed(t, ch)
}

func TestLearnMovesExistingWatchWhenDestinationChanges(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	f.hub.Learn("a", "old-destination")

	// When
	f.hub.Learn("a", "new-destination")
	target := receive(t, f.accepted)
	nextFrame(t, target, "subscribe")
	send(t, target, `{"type":"snapshot","id":"sbx","status":"stopped","version":1}`)

	// Then
	require.Equal(t, "stopped", receive(t, ch).Status)
	expectClosed(t, p.done)
	release()
	expectClosed(t, ch)
}

func TestLearnKeepsOtherRegionWhenSharedDestinationChanges(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	f.hub.Learn("a", "shared")
	f.hub.Learn("b", "shared")
	other, releaseB := f.hub.Watch(t.Context(), "other", "b")
	defer releaseB()
	original := receive(t, f.accepted)
	nextFrame(t, original, "subscribe")
	moving, releaseA := f.hub.Watch(t.Context(), "moving", "a")
	defer releaseA()
	f.clock.advance(flushDelay)
	nextFrame(t, original, "subscribe")

	// When
	f.hub.Learn("a", "replacement")
	replacement := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "moving"}}, subscriptions(t, nextFrame(t, replacement, "subscribe")))

	// Then
	send(t, original, `{"type":"event","id":"other","status":"paused","version":1}`)
	send(t, replacement, `{"type":"snapshot","id":"moving","status":"running","version":1}`)
	require.Equal(t, "paused", receive(t, other).Status)
	require.Equal(t, "running", receive(t, moving).Status)
}

func TestRegionalNameDoesNotAliasOpaqueDestination(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	f.hub.Learn("a", "b")
	_, releaseA := f.hub.Watch(t.Context(), "first", "a")
	defer releaseA()
	destination := receive(t, f.accepted)
	nextFrame(t, destination, "subscribe")

	// When
	ch, releaseB := f.hub.Watch(t.Context(), "second", "b")
	defer releaseB()

	// Then: an opaque destination named "b" is not the region named "b".
	regional := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "second"}}, subscriptions(t, nextFrame(t, regional, "subscribe")))
	send(t, regional, `{"type":"snapshot","id":"second","status":"running","version":1}`)
	require.Equal(t, "running", receive(t, ch).Status)
}

func TestMovingAWatchIntoAWatchedTargetKeepsTheOldestWatchStart(t *testing.T) {
	// Given: the moving entry has been watched for a minute; the target's
	// entry for the same id only just started.
	f := newFixture(t, 0)
	f.hub.mu.Lock()
	source := f.hub.session(endpointKey{value: "a"}, "a")
	target := f.hub.session(endpointKey{value: "endpoint", learned: true}, "a")
	oldest := f.clock.Now().Add(-time.Minute)
	moving := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: source}
	staying := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: target}
	source.entries["sbx"] = &entry[Update]{
		region: "a", listeners: map[*listener[Update]]struct{}{moving: {}}, watchedSince: oldest, version: -1,
	}
	target.entries["sbx"] = &entry[Update]{
		region: "a", listeners: map[*listener[Update]]struct{}{staying: {}}, watchedSince: f.clock.Now(), version: -1,
	}
	// When
	source.move("sbx", target)
	got := target.entries["sbx"].watchedSince
	f.hub.mu.Unlock()
	// Then: the stale sweep keeps treating it as a long wait.
	require.Equal(t, oldest, got)
}

func TestMovingAWatchSignalsItsReadingChange(t *testing.T) {
	for _, test := range []struct {
		name                string
		sourceRead, targetR bool
	}{
		{"the old socket is dead and the new one decides", true, false},
		{"the new socket cannot decide", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: a watch whose session reads (or decides) as sourceRead.
			f := newFixture(t, 0)
			f.hub.mu.Lock()
			source := f.hub.session(endpointKey{value: "a"}, "a")
			target := f.hub.session(endpointKey{value: "endpoint", learned: true}, "a")
			source.reading, target.reading = test.sourceRead, test.targetR
			moving := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: source}
			source.entries["sbx"] = &entry[Update]{
				region: "a", listeners: map[*listener[Update]]struct{}{moving: {}}, version: -1,
			}
			live := f.hub.liveness(moving, "sbx")
			f.hub.mu.Unlock()
			reading, changes := live.Reading()
			require.Equal(t, test.sourceRead, reading)
			// When: routing moves the watch to the target session.
			f.hub.mu.Lock()
			source.move("sbx", target)
			f.hub.mu.Unlock()
			// Then: the watch is told, and now reports the target's mode and
			// one move.
			expectClosed(t, changes)
			reading, _ = live.Reading()
			require.Equal(t, test.targetR, reading)
			require.Equal(t, uint64(1), live.Moves())
		})
	}
}

func TestMovingAWatchIntoAWatchedTargetWakesItsRefusalWaitAndKeepsTheTargetsRefusal(t *testing.T) {
	// Given: the moving watch waits for a refusal of its id, and its session
	// refused the id later than the target did.
	f := newFixture(t, 0)
	f.hub.mu.Lock()
	source := f.hub.session(endpointKey{value: "a"}, "a")
	target := f.hub.session(endpointKey{value: "endpoint", learned: true}, "a")
	moving := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: source}
	staying := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: target}
	targetRefused := f.clock.Now().Add(-time.Minute)
	signal := make(chan struct{})
	source.entries["sbx"] = &entry[Update]{
		region: "a", listeners: map[*listener[Update]]struct{}{moving: {}}, version: -1,
		limitedAt: f.clock.Now(), limitSignal: signal,
	}
	target.entries["sbx"] = &entry[Update]{
		region: "a", listeners: map[*listener[Update]]struct{}{staying: {}}, version: -1, limitedAt: targetRefused,
	}
	// When
	source.move("sbx", target)
	got := target.entries["sbx"].limitedAt
	f.hub.mu.Unlock()
	// Then: the moved watch's wait wakes (it starts its check over on the
	// target), and the target's own refusal time stands.
	expectClosed(t, signal)
	require.Equal(t, targetRefused, got)
}

func TestEveryNotFoundFromAStaleLearnedEndpointAsksTheRegion(t *testing.T) {
	for _, order := range []string{"together", "second after the move"} {
		t.Run(order, func(t *testing.T) {
			// Given: two ids of region a, and one of region b, on one learned
			// socket; the a ids have been seen (deleting).
			f := newFixture(t, 0)
			f.hub.Learn("a", "shared")
			f.hub.Learn("b", "shared")
			first, releaseFirst := f.hub.Watch(t.Context(), "first", "a")
			defer releaseFirst()
			p := receive(t, f.accepted)
			nextFrame(t, p, "subscribe")
			second, releaseSecond := f.hub.Watch(t.Context(), "second", "a")
			defer releaseSecond()
			other, releaseOther := f.hub.Watch(t.Context(), "other", "b")
			defer releaseOther()
			f.clock.advance(flushDelay)
			nextFrame(t, p, "subscribe")
			send(t, p, `{"type":"snapshot","id":"first","status":"deleting","version":1}`)
			send(t, p, `{"type":"snapshot","id":"second","status":"deleting","version":1}`)
			send(t, p, `{"type":"snapshot","id":"other","status":"running","version":1}`)
			require.Equal(t, "deleting", receive(t, first).Status)
			require.Equal(t, "deleting", receive(t, second).Status)
			require.Equal(t, "running", receive(t, other).Status)

			// When: the learned socket answers NOT_FOUND for both a ids
			// (was_known=false), the second together with the first or only
			// after the move.
			send(t, p, `{"type":"error","id":"first","code":"NOT_FOUND","was_known":false}`)
			if order == "together" {
				send(t, p, `{"type":"error","id":"second","code":"NOT_FOUND","was_known":false}`)
			}
			regional := receive(t, f.accepted)
			frame := nextFrame(t, regional, "subscribe")
			if order != "together" {
				send(t, p, `{"type":"error","id":"second","code":"NOT_FOUND","was_known":false}`)
				send(t, p, `{"type":"snapshot","id":"second","status":"destroyed","version":9}`)
			}

			// Then: both a ids re-subscribe on the region's socket, in one
			// frame; neither watch ends nor learns anything from the old
			// socket; the first frames from the region's socket decide them.
			// (as ids the client has seen).
			require.ElementsMatch(t, []subscription{{ID: "first", Known: true}, {ID: "second", Known: true}}, subscriptions(t, frame))
			select {
			case update := <-first:
				t.Fatalf("first got %+v", update)
			case update := <-second:
				t.Fatalf("second got %+v", update)
			default:
			}
			send(t, regional, `{"type":"snapshot","id":"first","status":"deleting","version":2}`)
			send(t, regional, `{"type":"snapshot","id":"second","status":"deleting","version":2}`)
			require.Equal(t, "deleting", receive(t, first).Status)
			require.Equal(t, "deleting", receive(t, second).Status)
			require.Empty(t, f.hub.Destination("a"))
			// And the b id stays on the learned socket, which still decides
			// it.
			require.Equal(t, "shared", f.hub.Destination("b"))
			send(t, p, `{"type":"event","id":"other","status":"paused","version":2}`)
			require.Equal(t, "paused", receive(t, other).Status)
		})
	}
}

func TestALearnedValueEqualToItsOwnRegionTagRetriesByRegionOnce(t *testing.T) {
	// Given: region a's learned value is "a", its own tag. Learned values
	// and region tags key sessions apart, so the id rides a learned session
	// distinct from region a's own.
	f := newFixture(t, 0)
	f.hub.Learn("a", "a")
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	learned := receive(t, f.accepted)
	nextFrame(t, learned, "subscribe")

	// When: the learned session answers NOT_FOUND, then so does the region's.
	send(t, learned, `{"type":"error","id":"sbx","code":"NOT_FOUND","was_known":false}`)
	regional := receive(t, f.accepted)
	nextFrame(t, regional, "subscribe")
	send(t, regional, `{"type":"error","id":"sbx","code":"NOT_FOUND","was_known":false}`)

	// Then: the second is decided (an unknown id: the watch closes for the
	// batched reads), not retried: no third session.
	expectClosed(t, ch)
	require.Empty(t, f.hub.Destination("a"))
	select {
	case p := <-f.accepted:
		t.Fatalf("a third connection: %v", p)
	default:
	}
}

func TestALearnedValueEqualToAnotherRegionsTagDoesNotShareThatRegionsSession(t *testing.T) {
	// Given: region a's own session holds one id; region b's learned value
	// is "a", region a's tag.
	f := newFixture(t, 0)
	other, releaseOther := f.hub.Watch(t.Context(), "other", "a")
	defer releaseOther()
	regionA := receive(t, f.accepted)
	nextFrame(t, regionA, "subscribe")
	f.hub.Learn("b", "a")

	// When: a b id is watched, and its learned session answers NOT_FOUND.
	ch, release := f.hub.Watch(t.Context(), "sbx", "b")
	defer release()
	learned := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "sbx"}}, subscriptions(t, nextFrame(t, learned, "subscribe")))
	send(t, learned, `{"type":"error","id":"sbx","code":"NOT_FOUND","was_known":false}`)

	// Then: it is retried on region b's own session; region a's id stays.
	regionB := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "sbx"}}, subscriptions(t, nextFrame(t, regionB, "subscribe")))
	send(t, regionB, `{"type":"snapshot","id":"sbx","status":"running","version":1}`)
	require.Equal(t, "running", receive(t, ch).Status)
	send(t, regionA, `{"type":"snapshot","id":"other","status":"running","version":1}`)
	require.Equal(t, "running", receive(t, other).Status)
}

// watchedLayout is each session's region and watched ids, by key.
func watchedLayout(h *Hub[Update]) map[endpointKey][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	layout := make(map[endpointKey][]string)
	for key, s := range h.regions {
		ids := []string{s.region}
		for id, e := range s.entries {
			if len(e.listeners) > 0 {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids[1:])
		layout[key] = ids
	}
	return layout
}

func TestRelearningFromAValueEqualToAnotherRegionsTagMovesOnlyThatRegionsIDs(t *testing.T) {
	// Given: region a's own session holds "abc"; region b learned "a"
	// (region a's tag), and its "ghi" rides a learned session of its own.
	f := newFixture(t, 0)
	_, releaseA := f.hub.Watch(t.Context(), "abc", "a")
	defer releaseA()
	regionA := receive(t, f.accepted)
	nextFrame(t, regionA, "subscribe")
	f.hub.Learn("b", "a")
	chB, releaseB := f.hub.Watch(t.Context(), "ghi", "b")
	defer releaseB()
	learned := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "ghi"}}, subscriptions(t, nextFrame(t, learned, "subscribe")))

	// When: region b learns "endpoint-x".
	f.hub.Learn("b", "endpoint-x")

	// Then: only ghi moves; region a's session keeps its key and abc.
	replacement := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "ghi"}}, subscriptions(t, nextFrame(t, replacement, "subscribe")))
	require.Equal(t, map[endpointKey][]string{
		{value: "a"}:                         {"a", "abc"},
		{value: "endpoint-x", learned: true}: {"b", "ghi"},
	}, watchedLayout(f.hub))
	send(t, replacement, `{"type":"snapshot","id":"ghi","status":"running","version":1}`)
	require.Equal(t, "running", receive(t, chB).Status)
}

func TestARegionRetryLandsOnASessionThatDialsTheRegion(t *testing.T) {
	// Given: region c learned "b" (region b's tag); region b then learns
	// "endpoint-x", so its session becomes that learned one.
	f := newFixture(t, 0)
	_, releaseABC := f.hub.Watch(t.Context(), "abc", "b")
	defer releaseABC()
	regionB := receive(t, f.accepted)
	nextFrame(t, regionB, "subscribe")
	f.hub.Learn("c", "b")
	_, releaseDEF := f.hub.Watch(t.Context(), "def", "c")
	defer releaseDEF()
	learnedC := receive(t, f.accepted)
	nextFrame(t, learnedC, "subscribe")
	f.hub.Learn("b", "endpoint-x")

	// When: the learned sessions answer NOT_FOUND, and a new c watch starts
	// in between.
	send(t, learnedC, `{"type":"error","id":"def","code":"NOT_FOUND","was_known":false}`)
	regionC := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "def"}}, subscriptions(t, nextFrame(t, regionC, "subscribe")))
	_, releaseGHI := f.hub.Watch(t.Context(), "ghi", "c")
	defer releaseGHI()
	f.clock.advance(flushDelay)
	require.Equal(t, []subscription{{ID: "ghi"}}, subscriptions(t, nextFrame(t, regionC, "subscribe")))
	send(t, regionB, `{"type":"error","id":"abc","code":"NOT_FOUND","was_known":false}`)
	retried := receive(t, f.accepted)
	require.Equal(t, []subscription{{ID: "abc"}}, subscriptions(t, nextFrame(t, retried, "subscribe")))

	// Then: every watched id is on a session of its own region.
	require.Empty(t, f.hub.Destination("b"))
	require.Empty(t, f.hub.Destination("c"))
	layout := watchedLayout(f.hub)
	require.Equal(t, []string{"c", "def", "ghi"}, layout[endpointKey{value: "c"}])
	require.Equal(t, []string{"b", "abc"}, layout[endpointKey{value: "b"}])
	for key, ids := range layout {
		if key != (endpointKey{value: "c"}) && key != (endpointKey{value: "b"}) {
			require.Len(t, ids, 1, "session %v still watches %v", key, ids[1:])
		}
	}
}
