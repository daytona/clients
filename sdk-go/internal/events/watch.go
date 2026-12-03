// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"time"

	"github.com/coder/websocket"
)

// FrameStamp identifies the current socket and its most recent incoming frame.
// Compare stamps to detect a frame or socket replacement during a poll.
type FrameStamp struct {
	// LastFrameAt is when the socket last heard a frame, or opened (it paces
	// the liveness ping).
	LastFrameAt time.Time
	// LastReceivedAt is when a frame last arrived: opening a socket is no
	// frame.
	LastReceivedAt time.Time
	connection     *websocket.Conn
}

// WatchLiveness supplies concurrency-safe socket activity for one watch.
// Frame follows the watch when routing moves it to another socket. Jitter
// applies the hub's +/-10% scheduling jitter. Both functions are non-nil for
// an available watch; a watch without an observation channel has zero liveness.
// Timestamps use the hub clock, which is the wall clock in production.
// Resubscribe asks the server for a fresh snapshot of the watched id, batched
// into the session's next subscribe frame; the snapshot that answers carries
// Update.Answered. Reading reports whether the watch's session reads its
// sandboxes in batches (no socket can decide them) and a channel closed when
// that changes.
type WatchLiveness struct {
	RegisteredAt time.Time
	Frame        func() FrameStamp
	Jitter       func(time.Duration) time.Duration
	Resubscribe  func()
	Reading      func() (bool, <-chan struct{})
	// SentAt is when the latest subscribe of the watched id went out on the
	// watch's current socket (zero before one has), and a channel closed when
	// the next one goes out (or the watch moves to another entry), so a
	// caller waiting for a queued re-subscribe needs no polling.
	SentAt func() (time.Time, <-chan struct{})
	// Limited is when the watched id was last refused with LIMIT on the
	// watch's current socket (zero when it has not been), and a channel
	// closed at the next refusal: the id then gets no snapshot.
	Limited func() (time.Time, <-chan struct{})
	// Pending reports that a snapshot of the id was on its way when the watch
	// registered (the held state is hidden meanwhile): it answers a subscribe
	// sent before the watch.
	Pending bool
	// Moves counts the times routing moved the watch to another session: a
	// subscribe or snapshot of the session it left (or one the target sent
	// for its own watches before the move) answers none of its requests.
	// Each move also closes the Reading channel.
	Moves func() uint64
}

// Watch subscribes until ctx ends or release is called. Release is idempotent.
// Slow consumers receive the latest observation, not an unbounded event backlog.
func (h *Hub[T]) Watch(ctx context.Context, id, region string) (<-chan T, func()) {
	updates, release, _ := h.WatchWithLiveness(ctx, id, region)
	return updates, release
}
