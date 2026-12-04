// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"math"
	"slices"
	"time"
)

type batch struct {
	kind string
	ids  []subscription
	// runs holds, for a subscribe, the entry.run each id was sent for, and
	// builtAt when the frame was built.
	runs    []uint64
	builtAt time.Time
}

func (l *socketLoop[T]) schedule(now time.Time) {
	s := l.session
	if !s.active() {
		return
	}
	if !now.Before(l.reconcile) {
		for _, e := range s.entries {
			s.visits++
			if len(e.listeners) > 0 {
				e.fresh = true
			}
		}
		s.flushAt = now
		l.reconcile = now.Add(s.hub.jitter(s.hub.config.ReconcileInterval))
	}
	if !now.Before(l.sweepAt) {
		s.sweep(now)
		l.sweepAt = now.Add(sweepInterval)
	}
	l.retryRefused(now)
}

// retryRefused re-subscribes the refused ids whose retry is due, at most
// maxFrameIDs per pass (the rest wait refusedDelay more). It scans the
// entries only once refusedDue is: most passes cost nothing here.
func (l *socketLoop[T]) retryRefused(now time.Time) {
	s := l.session
	if s.refusedDue.IsZero() || now.Before(s.refusedDue) {
		return
	}
	s.refusedDue = time.Time{}
	retries := 0
	for _, e := range s.entries {
		s.visits++
		if e.refusedAt.IsZero() {
			continue
		}
		if len(e.listeners) == 0 || now.Before(e.refusedAt) {
			// Still refused: tracked, unless it has no listener and is
			// already due (watch tracks it again when one joins), so the
			// tracked time never stays at or before now.
			if now.Before(e.refusedAt) {
				s.refuse(e, e.refusedAt)
			}
			continue
		}
		if retries >= maxFrameIDs {
			s.refuse(e, now.Add(refusedDelay))
			continue
		}
		e.refusedAt, e.fresh, s.flushAt = time.Time{}, true, now
		retries++
	}
}

// staleThreshold is how long a watched id may stay silent before it is
// re-subscribed: half its watch's age, at least staleAfterMin, at most the
// ceiling (staleAfter, or staleSlow once the watch is older than
// staleSlowAfter; the ceiling when the watch's start is unknown).
func staleThreshold(now, watchedSince time.Time) time.Duration {
	if watchedSince.IsZero() {
		return staleAfter
	}
	age := now.Sub(watchedSince)
	ceiling := staleAfter
	if age >= staleSlowAfter {
		ceiling = staleSlow
	}
	return min(ceiling, max(staleAfterMin, age/2))
}

func (s *session[T]) sweep(now time.Time) {
	stale := make([]string, 0, len(s.entries))
	for id, e := range s.entries {
		s.visits++
		quiet := now.Sub(e.heardAt)
		if e.pending && quiet < staleAfter {
			// Its subscribe went out recently and the answer is still due:
			// asking again would only add load where the server is slowest.
			continue
		}
		silent := quiet >= staleThreshold(now, e.watchedSince)
		if len(e.listeners) > 0 && !e.fresh && e.refusedAt.IsZero() && silent {
			stale = append(stale, id)
		}
	}
	slices.SortFunc(stale, func(a, b string) int { return s.entries[a].heardAt.Compare(s.entries[b].heardAt) })
	for _, id := range stale[:min(len(stale), 1500)] {
		s.entries[id].fresh = true
		s.flushAt = now
	}
}

// markSent records when the subscribe frames of batches were written (under
// the hub lock, after the write succeeded): the send time a snapshot answer
// is paired with, and the SentAt a final check waits for. Recording it before
// the write would let a blocked write start a final check's silence window
// before the re-subscribe reached the server. The socket loop dispatches no
// frame between the write and this call, so no answer is paired early.
func (s *session[T]) markSent(batches []batch, at time.Time) {
	stamps := make([][]time.Time, len(batches))
	for index, b := range batches {
		stamps[index] = make([]time.Time, len(b.ids))
		for id := range b.ids {
			stamps[index][id] = at
		}
	}
	s.markSentEach(batches, stamps)
}

// markSentEach is markSent with each id's own send time (stamps, aligned with
// each batch's ids): when its frame's write began.
func (s *session[T]) markSentEach(batches []batch, stamps [][]time.Time) {
	for number, b := range batches {
		if b.kind != "subscribe" {
			continue
		}
		for index, sub := range b.ids {
			e := s.entries[sub.ID]
			at := stamps[number][index]
			switch {
			case e == nil || len(e.listeners) == 0:
			case e.run == b.runs[index]:
				e.sentAt, e.lastSent = append(e.sentAt, at), at
				e.signalSent()
			default:
				// Built for an earlier run of listeners, before the current
				// one began: the server still answers it, so it keeps its
				// place in the pairing, stamped with its build time, so its
				// answer never counts as sent since the current run began;
				// and it is not the current run's subscribe (no SentAt).
				e.sentAt = append(e.sentAt, b.builtAt)
			}
		}
	}
}

// flushDue is when the next flush runs: when one was asked for (flushAt), but
// never sooner than flushDelay after the connection's last flush. Every path
// that asks for a flush (a new watch, the budget's deferral, the stale sweep,
// the refused-id retries, reconcile, a final check) goes through it, so the
// connection flushes at most once per flushDelay: at most 20 flushes a second.
func (s *session[T]) flushDue() time.Time {
	if s.flushAt.IsZero() || s.lastFlushAt.IsZero() {
		return s.flushAt
	}
	if next := s.lastFlushAt.Add(flushDelay); next.After(s.flushAt) {
		return next
	}
	return s.flushAt
}

func (s *session[T]) pending(now time.Time) []batch {
	if due := s.flushDue(); due.IsZero() || now.Before(due) {
		return nil
	}
	s.flushAt, s.lastFlushAt = time.Time{}, now
	// The server's subscribe budget: ids beyond it wait for the next flush.
	s.tokens = min(subscribeBurst, s.tokens+now.Sub(s.tokensAt).Seconds()*subscribeRate)
	s.tokensAt = now
	subscribe := batch{kind: "subscribe", builtAt: now}
	unsubscribe := batch{kind: "unsubscribe"}
	deferred := 0
	for id, e := range s.entries {
		s.visits++
		if len(e.listeners) == 0 {
			if e.sent {
				unsubscribe.ids = append(unsubscribe.ids, subscription{ID: id})
			}
			delete(s.entries, id)
			continue
		}
		if e.fresh && e.refusedAt.IsZero() {
			if s.tokens < 1 {
				deferred++
				continue
			}
			s.tokens--
			_, known := s.hub.known[id]
			subscribe.ids = append(subscribe.ids, subscription{ID: id, Known: known})
			subscribe.runs = append(subscribe.runs, e.run)
			e.pending, e.sent, e.fresh, e.heardAt = true, true, false, now
			// Its send time is recorded once the frame is written (markSent).
		}
	}
	if deferred > 0 {
		// Wait until a full frame's worth (or every deferred id) has accrued,
		// rather than flushing one id at a time. The wait is rounded up to a
		// whole nanosecond: rounded down, a bucket a hair short of one token
		// would set the flush at this same instant, which accrues nothing, and
		// the loop would spin there.
		want := float64(min(maxFrameIDs, deferred))
		s.flushAt = now.Add(time.Duration(math.Ceil(float64(time.Second) / subscribeRate * (want - s.tokens))))
	}
	// Free capacity before accepting fresh subscriptions.
	return []batch{unsubscribe, subscribe}
}
