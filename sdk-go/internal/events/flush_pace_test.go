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
// that sent frames ran, and how many frames it sent.
func paceScene(t *testing.T, s *session[Update], span time.Duration, arrive func(now time.Time)) (at []time.Time, frames []int) {
	t.Helper()
	far := s.hub.clock.Now().Add(time.Hour)
	l := &socketLoop[Update]{session: s, sweepAt: far, reconcile: far}
	s.lastFrameAt = far
	start := s.hub.clock.Now()
	tick := start
	for now := start; now.Before(start.Add(span)); {
		for !tick.After(now) {
			arrive(tick)
			tick = tick.Add(time.Millisecond)
		}
		l.schedule(now)
		count := 0
		for _, b := range s.pending(now) {
			count += int(math.Ceil(float64(len(b.ids)) / maxFrameIDs))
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
	return at, frames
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
	at, frames := paceScene(t, s, 3*time.Second, func(tick time.Time) {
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
	t.Logf("%d flushes, at most %d frames in a second", len(at), most)
	require.LessOrEqual(t, most, 20+8)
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
	at, frames := paceScene(t, s, 3*time.Second, func(time.Time) {})

	// Then: their retries go out in flushes at least the flush delay apart.
	most := checkPace(t, at, frames)
	t.Logf("%d flushes, at most %d frames in a second", len(at), most)
	require.LessOrEqual(t, len(at), 2)
}
