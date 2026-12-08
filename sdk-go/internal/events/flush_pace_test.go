// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// paceScene drives one session's flushes as the socket loop does: at each
// instant it runs schedule and pending, and it wakes at nextDeadline or when
// arrive (called once a millisecond) adds work. It returns when each flush
// that sent frames ran, how many frames it sent, and how many times each id
// was subscribed.
func paceScene(
	t *testing.T, s *session[Update], span time.Duration, arrive func(now time.Time),
) (at []time.Time, frames []int, subscribed map[string]int) {
	t.Helper()
	far := s.hub.clock.Now().Add(time.Hour)
	l := &socketLoop[Update]{session: s, sweepAt: far, reconcile: far}
	s.lastFrameAt = far
	start := s.hub.clock.Now()
	tick := start
	subscribed = map[string]int{}
	for now := start; now.Before(start.Add(span)); {
		for !tick.After(now) {
			arrive(tick)
			tick = tick.Add(time.Millisecond)
		}
		l.schedule(now)
		count := 0
		for _, b := range s.pending(now) {
			count += int(math.Ceil(float64(len(b.ids)) / maxFrameIDs))
			if b.kind == "subscribe" {
				for _, sub := range b.ids {
					subscribed[sub.ID]++
				}
			}
		}
		if count > 0 {
			at, frames = append(at, now), append(frames, count)
		}
		next := l.nextDeadline()
		if next.After(tick) {
			next = tick
		}
		require.True(t, next.After(now), "the loop would spin at %s", now)
		now = next
	}
	return at, frames, subscribed
}

func checkPace(t *testing.T, at []time.Time, frames []int) (mostPerSecond int) {
	t.Helper()
	first := 0
	sum := 0
	for last := range at {
		if last > 0 {
			require.GreaterOrEqual(t, at[last].Sub(at[last-1]), flushDelay, "flush %d", last)
		}
		sum += frames[last]
		for at[last].Sub(at[first]) >= time.Second {
			sum -= frames[first]
			first++
		}
		mostPerSecond = max(mostPerSecond, sum)
	}
	return mostPerSecond
}

func TestFreshIDsArrivingUnderTheBudgetRateKeepTheFlushPace(t *testing.T) {
	// Given: a session whose subscribe budget is spent.
	f := newFixture(t, 0)
	now := f.clock.Now()
	s := &session[Update]{hub: f.hub, entries: make(map[string]*entry[Update]), tokens: 0, tokensAt: now}
	// The session is not the hub's: nothing else touches it, and the loop
	// helpers (nextDeadline) take the hub lock themselves.

	// When: fresh ids arrive at 7,900 a second for 3 s (just under the
	// budget's 8,000), so the deferred count, and with it the budget's
	// deferral, keeps shrinking.
	added := 0
	at, frames, subscribed := paceScene(t, s, 3*time.Second, func(tick time.Time) {
		// 7,900 a second: the ids due by this millisecond's end.
		due := int(tick.Sub(now)/time.Millisecond+1) * 7900 / 1000
		for ; added < due; added++ {
			s.entries[fmt.Sprintf("sbx-%06d", added)] = &entry[Update]{
				listeners: map[*listener[Update]]struct{}{{}: {}}, fresh: true,
			}
		}
		s.changed()
	})

	// Then: no two flushes are closer than the flush delay, and no second
	// carries more than 20 flushes' worth of frames (each of up to 1,000
	// ids, the budget's 8,000 a second at most).
	most := checkPace(t, at, frames)
	t.Logf("%d flushes, at most %d frames in a second, %d of %d ids subscribed", len(at), most, len(subscribed), added)
	require.LessOrEqual(t, most, 20+8)
	// And the work was done: each id subscribed exactly once, and every id
	// but those still deferred at the end. The budget refills at 8,000 ids
	// a second, faster than they arrive, so no backlog builds: an id waits at
	// most for its flush to collect a frame's worth of budget (1,000 ids,
	// 125 ms) and for the flush pace (50 ms), so at most the ids of the last
	// 175 ms (7,900 x 0.175, about 1,383) are left.
	require.NotEmpty(t, at)
	for id, times := range subscribed {
		require.Equal(t, 1, times, id)
	}
	require.GreaterOrEqual(t, len(subscribed), added-1383)
}

func TestRefusedIDsComingDueOverAFewMillisecondsKeepTheFlushPace(t *testing.T) {
	// Given: 1,000 ids refused one frame each over 5 ms, so their retries
	// come due over 5 ms, 2 s later.
	f := newFixture(t, 0)
	now := f.clock.Now()
	s := &session[Update]{hub: f.hub, entries: make(map[string]*entry[Update]), tokens: subscribeBurst, tokensAt: now}
	// The session is not the hub's: nothing else touches it, and the loop
	// helpers (nextDeadline) take the hub lock themselves.
	for index := range 1000 {
		e := &entry[Update]{listeners: map[*listener[Update]]struct{}{{}: {}}, sent: true}
		s.entries[fmt.Sprintf("sbx-%04d", index)] = e
		s.refuse(e, now.Add(refusedDelay+time.Duration(index)*5*time.Microsecond))
	}

	// When
	at, frames, subscribed := paceScene(t, s, 3*time.Second, func(time.Time) {})

	// Then: their retries go out in flushes at least the flush delay apart.
	most := checkPace(t, at, frames)
	t.Logf("%d flushes, at most %d frames in a second", len(at), most)
	require.LessOrEqual(t, len(at), 2)
	// And every refused id was subscribed again, exactly once.
	require.NotEmpty(t, at)
	require.Len(t, subscribed, 1000)
	for id, times := range subscribed {
		require.Equal(t, 1, times, id)
	}
}
