// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"errors"
	"time"

	"github.com/coder/websocket"
)

type received struct {
	frame frame
	valid bool
	err   error
}

type socketLoop[T any] struct {
	session *session[T]
	conn    *websocket.Conn
	// pingAt is when the liveness ping went out, while it is unanswered.
	pingAt    time.Time
	sweepAt   time.Time
	reconcile time.Time
}

func (s *session[T]) connected(conn *websocket.Conn) (failure error) {
	h := s.hub
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	conn.SetReadLimit(maxServerFrame)
	incoming := make(chan received, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		readFrames(ctx, conn, incoming)
	}()
	defer func() {
		// CloseNow bounds owned teardown independently of an unresponsive peer.
		// Concurrent CloseNow cannot interrupt coder/websocket's Close handshake.
		failure = errors.Join(failure, conn.CloseNow())
		cancel()
		<-exited
	}()
	now := h.clock.Now()
	loop := socketLoop[T]{
		session: s, conn: conn, sweepAt: now.Add(sweepInterval),
		reconcile: now.Add(h.jitter(h.config.ReconcileInterval)),
	}
	h.mu.Lock()
	// A new socket has received nothing yet: its first frame sets
	// LastReceivedAt (the previous socket's frames are not its own).
	s.frame = FrameStamp{LastFrameAt: now, connection: conn}
	s.flushAt = now // Reconnect resubscribes every live ID immediately.
	s.mints = 0
	// The subscribe budget is per socket: a new one starts with the full burst.
	s.tokens, s.tokensAt = subscribeBurst, now
	// Watches read in batches keep reading until the socket proves itself
	// with its first frame.
	h.mu.Unlock()
	for {
		done, err := loop.tick(ctx)
		if done || err != nil {
			return err
		}
		t := h.clock.NewTimerAt(loop.nextDeadline())
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-s.wake:
		case <-t.C():
		case message := <-incoming:
			t.Stop()
			if message.err != nil {
				return message.err
			}
			h.mu.Lock()
			s.frame.LastFrameAt, loop.pingAt = h.clock.Now(), time.Time{}
			s.frame.LastReceivedAt = s.frame.LastFrameAt
			s.failures, s.refusals, s.attempt = 0, 0, 0
			// The socket's first frame: it decides for its watches again.
			s.setReading(false)
			if message.valid {
				s.dispatch(message.frame)
			}
			h.mu.Unlock()
			if message.valid && message.frame.Type == "ping" {
				if sendErr := writeFrame(ctx, conn, []byte(`{"type":"pong"}`)); sendErr != nil {
					return sendErr
				}
			}
		}
		t.Stop()
	}
}

func readFrames(ctx context.Context, conn *websocket.Conn, out chan<- received) {
	for {
		kind, data, err := conn.Read(ctx)
		message := received{err: err}
		if err == nil && kind == websocket.MessageText {
			message.frame, message.valid = decodeFrame(data)
		}
		select {
		case <-ctx.Done():
			return
		case out <- message:
		}
		if err != nil {
			return
		}
	}
}

func (l *socketLoop[T]) tick(ctx context.Context) (bool, error) {
	s, h := l.session, l.session.hub
	now := h.clock.Now()
	h.mu.Lock()
	idle := s.retired || (!s.active() && h.config.IdleClose > 0 &&
		!s.idleAt.IsZero() && !now.Before(s.idleAt.Add(h.config.IdleClose)))
	// No frame of any kind within the pong deadline of the liveness ping: the
	// socket is dead. Its watches stay, and the next socket resubscribes them.
	expired := !l.pingAt.IsZero() && !now.Before(l.pingAt.Add(pongDeadline))
	ping := s.active() && l.pingAt.IsZero() && !now.Before(s.frame.LastFrameAt.Add(pingAfter))
	l.schedule(now)
	batches := s.pending(now)
	h.mu.Unlock()
	if idle {
		return true, nil
	}
	if expired {
		// A silent peer counts as failure even after a successful upgrade.
		return false, context.DeadlineExceeded
	}
	stamps, sendErr := l.send(ctx, batches)
	if sendErr != nil {
		return false, sendErr
	}
	h.mu.Lock()
	s.markSentEach(batches, stamps)
	h.mu.Unlock()
	if ping {
		h.mu.Lock()
		l.pingAt = h.clock.Now()
		h.mu.Unlock()
		if err := writeFrame(ctx, l.conn, []byte(`{"type":"ping"}`)); err != nil {
			return false, err
		}
	}
	return false, nil
}

// send writes the subscription frames of batches, and returns for each id
// when its frame's write began: a lower bound of its send, so a frame written
// before a restart step registered never stamps as sent after it, however
// long the batch's later writes take.
func (l *socketLoop[T]) send(ctx context.Context, batches []batch) ([][]time.Time, error) {
	stamps := make([][]time.Time, len(batches))
	for index, frames := range batches {
		data, sizes, err := subscriptionFrameSizes(frames.kind, frames.ids)
		if err != nil {
			return nil, err
		}
		stamps[index] = make([]time.Time, 0, len(frames.ids))
		for frame, payload := range data {
			began := l.session.hub.clock.Now()
			if err = writeFrame(ctx, l.conn, payload); err != nil {
				return nil, err
			}
			for range sizes[frame] {
				stamps[index] = append(stamps[index], began)
			}
		}
	}
	return stamps, nil
}

func writeFrame(ctx context.Context, conn *websocket.Conn, payload []byte) error {
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(bounded, websocket.MessageText, payload)
}

// nextDeadline is when the loop must next wake: an absolute instant, so a
// clock that moves between computing it and arming the timer does not push
// the wake-up later.
func (l *socketLoop[T]) nextDeadline() time.Time {
	s, h := l.session, l.session.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	next := h.clock.Now().Add(maxTimer)
	consider := func(at time.Time) {
		if !at.IsZero() && at.Before(next) {
			next = at
		}
	}
	consider(s.flushAt)
	if !l.pingAt.IsZero() {
		consider(l.pingAt.Add(pongDeadline))
	}
	if s.active() {
		consider(l.sweepAt)
		consider(l.reconcile)
		if l.pingAt.IsZero() {
			consider(s.frame.LastFrameAt.Add(pingAfter))
		}
		for _, e := range s.entries {
			consider(e.refusedAt)
		}
	} else if h.config.IdleClose > 0 && !s.idleAt.IsZero() {
		consider(s.idleAt.Add(h.config.IdleClose))
	}
	return next
}
