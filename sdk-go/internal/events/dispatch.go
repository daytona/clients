// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import "time"

func (s *session[T]) dispatch(f frame) {
	switch f.Type {
	case "snapshot", "event":
		s.dispatchState(f)
	case "error":
		s.dispatchError(f)
	case "ping", "pong":
		// Socket liveness and ping responses belong to the connection loop.
	default:
		// Unknown frame names are forward-compatible extensions.
	}
}

func (s *session[T]) dispatchState(f frame) {
	if f.ID == nil {
		return
	}
	id := *f.ID
	s.hub.remember(id)
	e := s.entries[id]
	if e == nil || len(e.listeners) == 0 {
		return
	}
	var answered time.Time
	if f.Type == "snapshot" {
		answered = e.answered()
	}
	// While a snapshot is pending, an event older than the state held is
	// dropped, and so is one at its version that repeats it or that follows a
	// reconnect (nothing cached: the snapshot decides). One at its version
	// with another status corrects it (version_rule).
	if f.Type == "event" && e.pending &&
		(f.Version < e.version || (f.Version == e.version && (e.cached == nil || e.cached.Status == f.Status))) {
		return
	}
	e.pending = false
	if f.Version < e.version {
		if !answered.IsZero() && e.cached != nil {
			// An older snapshot still answers the subscribe: the newer state
			// the hub holds is current as of it.
			replay := *e.cached
			replay.Answered = answered
			s.publish(e, replay)
		}
		return
	}
	e.version, e.heardAt, e.refusedAt = f.Version, s.hub.clock.Now(), time.Time{}
	update := Update{Status: f.Status, Reason: f.Reason, At: e.heardAt, Version: f.Version, Wake: f.Wake}
	e.cached = &update
	update.Answered = answered
	s.publish(e, update)
}

// answered pops when the subscribe a snapshot or a per-id NOT_FOUND answers
// went out. Per the contract's subscribe semantics one socket answers an id's
// subscribes in order and may drop a superseded queued snapshot, so pairing
// with the oldest outstanding send never takes a snapshot as fresher than it
// is. A per-id LIMIT travels apart from the snapshot answers and carries no
// order (subscribe #2's LIMIT can arrive before subscribe #1's queued
// snapshot), so it is no answer to pop the oldest; it drops the newest send
// instead (refused). An extra old entry, from a folded snapshot, delays a
// confirmation or costs a later final check of the id one read (its own
// answer pairs with the older send); a retried subscribe appends its own send
// time.
func (e *entry[T]) answered() time.Time {
	if len(e.sentAt) == 0 {
		return time.Time{}
	}
	at := e.sentAt[0]
	e.sentAt = e.sentAt[1:]
	return at
}

// refused takes a per-id LIMIT: one subscribe of the id will get no answer.
// Which one is unknown (the refusal carries no order), so the newest
// outstanding send is dropped: every entry left is at or before the send its
// answer really answers, so an answer can only be judged older than it is,
// never newer, and refused retries do not pile up.
func (e *entry[T]) refused() {
	if len(e.sentAt) > 0 {
		e.sentAt = e.sentAt[:len(e.sentAt)-1]
	}
}

// publish delivers update to every listener of e. A listener receives every
// update, in order, as Python's and TypeScript's waits judge every frame:
// none replaces one the consumer has not taken yet (the stream already
// keeps a status before a repeat of the one last shown, and a restart's
// steps need the states in between).
func (s *session[T]) publish(e *entry[T], update Update) {
	for w := range e.listeners {
		w.deliver(s.hub, s.hub.config.Observe(update))
	}
}

func (s *session[T]) dispatchError(f frame) {
	if f.Code == "LIMIT" && f.ID == nil {
		now := s.hub.clock.Now()
		for _, e := range s.entries {
			if len(e.listeners) == 0 {
				continue
			}
			e.limit(now)
			if e.refusedAt.IsZero() {
				s.refuse(e, now.Add(refusedDelay))
			}
		}
		return
	}
	if f.ID == nil {
		return
	}
	id := *f.ID
	e := s.entries[id]
	if e == nil || len(e.listeners) == 0 {
		return
	}
	switch f.Code {
	case "LIMIT":
		// One subscribe of the id gets no answer: drop the newest send
		// (refused; a LIMIT travels apart from the snapshots, answered).
		e.refused()
		e.limit(s.hub.clock.Now())
		if e.refusedAt.IsZero() {
			s.refuse(e, s.hub.clock.Now().Add(refusedDelay))
		}
	case "NOT_FOUND":
		// Only NOT_FOUND is ordered with the snapshots it stands in for.
		e.answered()
		s.dispatchNotFound(id, f.WasKnown)
	case "MALFORMED":
		// An API read decides malformed IDs.
		for w := range e.listeners {
			s.release(id, w, true)
		}
	default:
		// Unknown error codes are inert, just like unknown frame types.
	}
}

func (s *session[T]) dispatchNotFound(id string, wasKnown bool) {
	if s.retryRegion(id) {
		return
	}
	e := s.entries[id]
	if wasKnown || s.hub.known[id] != nil || e.version >= 0 {
		s.publish(e, Update{NotFound: true, At: s.hub.clock.Now()})
	}
	// Without a terminal update, closing the watch requests an API read
	// for an initially invisible ID.
	for w := range e.listeners {
		s.release(id, w, true)
	}
}

// knownID links the bounded history in least-to-most-recent observation order.
// All links and the lookup map are protected by the hub lock.
type knownID struct {
	id             string
	previous, next *knownID
}

func (h *Hub[T]) remember(id string) {
	entry := h.known[id]
	switch entry {
	case nil:
		entry = &knownID{id: id}
		h.known[id] = entry
	case h.newest:
		return
	default:
		if entry.previous == nil {
			h.oldest = entry.next
		} else {
			entry.previous.next = entry.next
		}
		entry.next.previous = entry.previous
	}
	entry.previous, entry.next = h.newest, nil
	if h.newest == nil {
		h.oldest = entry
	} else {
		h.newest.next = entry
	}
	h.newest = entry
	if len(h.known) > 10000 {
		delete(h.known, h.oldest.id)
		h.oldest = h.oldest.next
		h.oldest.previous = nil
	}
}

// deliver queues update for the listener's consumer, under the hub lock:
// straight into out when nothing is waiting ahead of it, else onto the
// backlog, which a forwarding goroutine moves into out in order.
func (w *listener[T]) deliver(h *Hub[T], update T) {
	if w.closed {
		return
	}
	w.delivered.Add(1)
	if len(w.backlog) == 0 {
		select {
		case w.out <- update:
			return
		default:
		}
	}
	w.backlog = append(w.backlog, update)
	if !w.forwarding {
		w.forwarding = true
		if h.forwarding == nil {
			h.forwarding = make(map[*listener[T]]struct{})
		}
		h.forwarding[w] = struct{}{}
		h.workers.Go(func() { w.forward(h) })
	}
}

// forward moves the backlog into out, one update at a time, until it is
// empty or abandoned; a watch that ended while it ran is closed by it, once
// its backlog is delivered.
func (w *listener[T]) forward(h *Hub[T]) {
	for {
		h.mu.Lock()
		if w.abandoned || len(w.backlog) == 0 {
			w.forwarding = false
			delete(h.forwarding, w)
			if w.closed {
				close(w.out)
			}
			h.mu.Unlock()
			return
		}
		next := w.backlog[0]
		h.mu.Unlock()
		select {
		case w.out <- next:
			h.mu.Lock()
			if !w.abandoned {
				var zero T
				w.backlog[0] = zero
				w.backlog = w.backlog[1:]
			}
			h.mu.Unlock()
		case <-w.done:
		}
	}
}

// finish ends the watch: out closes now, or once a forwarding goroutine has
// delivered the backlog; without drain the backlog is dropped first.
func (w *listener[T]) finish(drain bool) {
	if !w.closed {
		w.closed = true
		if !w.forwarding {
			close(w.out)
		}
	}
	if !drain {
		w.abandon()
	}
}

// abandon drops the backlog and stops a forwarding goroutine (which then
// closes out): the consumer no longer reads.
func (w *listener[T]) abandon() {
	if w.abandoned {
		return
	}
	w.abandoned, w.backlog = true, nil
	close(w.done)
}
