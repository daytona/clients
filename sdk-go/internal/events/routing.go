// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import "time"

// Opaque destinations and regional tags occupy separate namespaces.
type endpointKey struct {
	value   string
	learned bool
}

func (h *Hub[T]) session(key endpointKey, region string) *session[T] {
	s := h.regions[key]
	if s == nil {
		s = &session[T]{
			hub: h, region: region, learned: key.learned, wake: make(chan struct{}, 1),
			entries: make(map[string]*entry[T]), dialCancel: func() {},
			changes: make(chan struct{}), tokens: subscribeBurst, tokensAt: h.clock.Now(),
		}
		h.regions[key] = s
	}
	return s
}

func (s *session[T]) start() {
	if !s.running && !s.permanent && !s.retired {
		s.running = true
		s.hub.workers.Go(s.run)
	}
}

// Destination is the endpoint learned for region, or "" when none is.
func (h *Hub[T]) Destination(region string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.destinations[region]
}

// Learn remembers an opaque destination from a successful sandbox mutation.
// It only groups regional sockets; it is never interpreted as a URL.
func (h *Hub[T]) Learn(region, destination string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.ctx.Err() != nil || region == "" || destination == "" {
		return
	}
	previous := h.destinations[region]
	if previous == destination {
		return
	}
	h.destinations[region] = destination
	key := endpointKey{value: region}
	if previous != "" {
		key = endpointKey{value: previous, learned: true}
	}
	destinationKey := endpointKey{value: destination, learned: true}
	source := h.regions[key]
	if source == nil {
		return
	}
	if h.regions[destinationKey] == nil && previous == "" {
		h.regions[destinationKey] = source
		delete(h.regions, key)
		source.learned = true
		return
	}
	target := h.session(destinationKey, region)
	for id, e := range source.entries {
		if e.region == region && len(e.listeners) > 0 {
			source.move(id, target)
		}
	}
	// Any other region still using this learned socket keeps its mapping.
	// A regional (unlearned) source can only hold this region's entries.
	for _, mapped := range h.destinations {
		if mapped == previous {
			return
		}
	}
	delete(h.regions, key)
	source.retired = true
	source.changed()
	source.dialCancel()
}

func (s *session[T]) move(id string, target *session[T]) {
	e := s.entries[id]
	delete(s.entries, id)
	if e.sent {
		// Leave a tombstone so the next flush drops the old server interest.
		s.entries[id] = &entry[T]{sent: true}
	}
	if held := target.entries[id]; held != nil && len(held.listeners) > 0 {
		// Its watches now follow held: wake any waiting on e's next send or
		// refusal. Their final check starts over on the target, after the
		// move, so the old session's refusal (e.limitedAt) answers none of
		// its requests, nor any of held's own watches: held's stands.
		e.signalSent()
		if e.limitSignal != nil {
			close(e.limitSignal)
			e.limitSignal = nil
		}
		for w := range e.listeners {
			held.listeners[w] = struct{}{}
			w.session = target
			w.moves++
		}
		held.fresh, held.cached = true, nil
		// The merged watch is as old as its oldest listener: the stale sweep
		// keeps treating a long wait as long.
		if !e.watchedSince.IsZero() && (held.watchedSince.IsZero() || e.watchedSince.Before(held.watchedSince)) {
			held.watchedSince = e.watchedSince
		}
	} else {
		// Its watches learn of the move at once (Moves), not when the target
		// sends its own subscribe.
		e.signalSent()
		e.sent, e.fresh, e.cached, e.refusedAt, e.sentAt, e.lastSent = false, true, nil, time.Time{}, nil, time.Time{}
		target.entries[id] = e
		for w := range e.listeners {
			w.session = target
			w.moves++
		}
	}
	target.idleAt = time.Time{}
	// The moved watches still wait on this session's Reading channel: wake
	// them to read the target's mode (a watch that held the target already
	// re-reads it harmlessly).
	s.signalChanges()
	target.start()
	target.changed()
	if !s.active() && s.idleAt.IsZero() {
		s.idleAt = s.hub.clock.Now()
	}
	s.changed()
}

// retryRegion handles a NOT_FOUND from a session chosen by a learned
// endpoint, which is no answer whatever was_known says: the hub forgets the
// id's region's endpoint if it still points here, and moves every watched id
// of that region on this session to the region's own session, which
// subscribes them in its next flush. Ids of other regions sharing this
// session stay. Decided by the session's own key, not the region map, so
// every NOT_FOUND from it is handled alike, also after the first one changed
// the map. False for a region's own session.
func (s *session[T]) retryRegion(id string) bool {
	if !s.learned {
		return false
	}
	region := s.entries[id].region
	if destination := s.hub.destinations[region]; destination != "" &&
		s.hub.regions[endpointKey{value: destination, learned: true}] == s {
		delete(s.hub.destinations, region)
	}
	target := s.hub.session(endpointKey{value: region}, region)
	var moving []string
	for other, e := range s.entries {
		if e.region == region && len(e.listeners) > 0 {
			moving = append(moving, other)
		}
	}
	for _, other := range moving {
		s.move(other, target)
	}
	return true
}
