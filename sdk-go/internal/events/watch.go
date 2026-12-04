// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"time"
)

// WatchLiveness supplies concurrency-safe socket activity for one watch; its
// functions follow the watch when routing moves it to another socket. Jitter
// applies the hub's +/-10% scheduling jitter and is non-nil for an available
// watch; a watch without an observation channel has zero liveness.
// Timestamps use the hub clock, which is the wall clock in production.
// Resubscribe asks the server for a fresh snapshot of the watched id, batched
// into the session's next subscribe frame (sent at once instead when within,
// the time it must go out in, is positive and shorter than the flush delay;
// the subscribe budget still applies); the snapshot that answers carries
// Update.Answered. Reading reports whether the watch's session reads its
// sandboxes in batches (no socket can decide them) and a channel closed when
// that changes, or when Open does. Open reports whether the session has an
// open connection now.
type WatchLiveness struct {
	Jitter      func(time.Duration) time.Duration
	Resubscribe func(within time.Duration)
	Reading     func() (bool, <-chan struct{})
	Open        func() bool
	// Delivered counts the updates the hub has handed to the watch so far.
	// Each reaches the channel, in order, while the watch lives: a consumer
	// that has received fewer can wait for the rest without missing one (an
	// update may still be on its way from the backlog into the channel).
	Delivered func() uint64
	// SentAt is when the latest subscribe of the watched id went out on the
	// watch's current socket (zero before one has), and a channel closed when
	// the next one goes out or routing moves the watch to another session
	// (Moves then counts the move), so a caller waiting for a queued
	// re-subscribe needs no polling.
	SentAt func() (time.Time, <-chan struct{})
	// Limited is when the watched id was last refused with LIMIT (zero when
	// it has not been), and a channel closed at the next refusal: the id then
	// gets no snapshot. The time survives a reconnect (a refusal a waiter has
	// not handled yet still counts), so it may come from an earlier socket: a
	// caller compares it with when its own request went out (the final check,
	// with its re-subscribe's send). A move to another session (Moves) starts
	// the caller's check over there, with a request sent after the move, so a
	// refusal from before it never counts: moved into a watch the target
	// already holds, the watch reads the target's refusal time, and the
	// channel it waited on is closed so it looks again.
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
// A consumer receives every observation, in order: the ones it has not taken
// yet wait in an ordered backlog, one entry per frame received for the id
// while it is busy, never replaced by a newer one. Release drops the backlog.
func (h *Hub[T]) Watch(ctx context.Context, id, region string) (<-chan T, func()) {
	updates, release, _ := h.WatchWithLiveness(ctx, id, region)
	return updates, release
}
