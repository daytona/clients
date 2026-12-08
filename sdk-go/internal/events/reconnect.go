// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"time"

	"github.com/coder/websocket"
)

func (s *session[T]) run() {
	h := s.hub
	for {
		h.mu.Lock()
		if h.ctx.Err() != nil || s.retired || s.permanent || !s.active() {
			s.releaseAll()
			clear(s.entries)
			s.running = false
			// Keep only cached fallback decisions; an idle endpoint needs no
			// parked goroutine, and can be recreated on its next watch.
			if !s.permanent && !h.clock.Now().Before(s.retryAt) {
				for key, current := range h.regions {
					if current == s {
						delete(h.regions, key)
					}
				}
			}
			h.mu.Unlock()
			return
		}
		delay := s.retryAt.Sub(h.clock.Now())
		h.mu.Unlock()
		if delay > 0 && !s.pause(delay) {
			continue
		}
		connection, err := s.connect()
		if err == nil {
			err = s.connected(connection.Socket)
		}
		h.mu.Lock()
		s.failed(connection, err)
		h.mu.Unlock()
	}
}

func (s *session[T]) connect() (Connection, error) {
	h := s.hub
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	h.mu.Lock()
	s.dialCancel = cancel
	if !s.active() {
		cancel()
	}
	h.mu.Unlock()
	connection, err := h.config.Connect(ctx, s.region)
	h.mu.Lock()
	s.dialCancel = func() {}
	h.mu.Unlock()
	return connection, err
}

func (s *session[T]) failed(connection Connection, err error) {
	h := s.hub
	s.setOpen(false)
	for id, e := range s.entries {
		e.sent, e.cached, e.fresh, e.sentAt, e.lastSent = false, nil, true, nil, time.Time{}
		// A refusal's cooldown belongs to the closed socket: the next one
		// subscribes the id at once. The refusal itself (limitedAt) stays: a
		// watch that has not handled it yet still reads at once.
		e.refusedAt = time.Time{}
		if len(e.listeners) == 0 {
			delete(s.entries, id)
		}
	}
	if h.ctx.Err() != nil {
		return
	}
	if connection.Permanent {
		// No socket for this endpoint: its watches close, and their owners
		// read in batches. It reads for good: a watch routing moves here
		// later (a learned endpoint) reads in batches too, as no worker will
		// start for it.
		s.permanent = true
		s.setReading(true)
		s.releaseAll()
		return
	}
	if err == nil || !s.active() {
		s.attempt, s.refusals = 0, 0
		return
	}
	if connection.MintRefused {
		// A 429 from the mint or the upgrade: not a failed connect. Mint
		// again after the larger of the hint lengthened by 0-20% and a
		// full-jitter back-off draw; the count resets only when a socket
		// opens. The watches are read in batches meanwhile when the next mint
		// is more than readWhileConnectAway away.
		delay := h.mintRefusedDelay(connection.RetryAfter, s.mints)
		if delay > readWhileConnectAway {
			s.setReading(true)
		}
		s.retryAt = h.clock.Now().Add(delay)
		s.mints++
		return
	}
	if websocket.CloseStatus(err) == 4401 {
		s.refusals++
		if s.refusals >= 3 {
			// Polling will surface the authoritative authentication failure:
			// the watches close, and new ones read in batches until a socket
			// opens again.
			s.retryAt = h.clock.Now().Add(h.fallbackRetryDelay())
			s.setReading(true)
			s.releaseAll()
			return
		}
	} else {
		s.refusals = 0
		s.failures++
	}
	// The server's retry hint is a floor: only the backoff itself is capped.
	delay := max(h.backoff(s.attempt), connection.RetryAfter)
	s.attempt++
	if s.failures >= failedConnects {
		// The watches are read in batches until a socket opens again, tried
		// after the fallback window (jittered, never sooner).
		delay = max(delay, h.fallbackRetryDelay())
		s.failures = 0
	}
	if delay > readWhileConnectAway {
		// The next connect is far away (a retry hint, the back-off, the
		// fallback window): the watches are read in batches meanwhile, until
		// the next socket's first frame.
		s.setReading(true)
	}
	s.retryAt = h.clock.Now().Add(delay)
}

func (s *session[T]) pause(delay time.Duration) bool {
	t := s.hub.clock.NewTimer(delay)
	defer t.Stop()
	for {
		select {
		case <-s.hub.ctx.Done():
			return false
		case <-t.C():
			return true
		case <-s.wake:
			s.hub.mu.Lock()
			active := s.active()
			s.hub.mu.Unlock()
			if !active {
				return false
			}
		}
	}
}
