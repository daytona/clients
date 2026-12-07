// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"math"
	"time"
)

const (
	flushDelay = 50 * time.Millisecond
	// A watched id is re-subscribed after half its watch's age of silence, at
	// least staleAfterMin and at most staleAfter, as the Python and TypeScript
	// hubs do: a young wait recovers a missed event within about a second.
	staleAfterMin = time.Second
	staleAfter    = 3 * time.Second
	// An id watched longer than staleSlowAfter has staleSlow as its ceiling
	// instead: a long wait costs no more than one snapshot per id every 15 s.
	staleSlowAfter = time.Minute
	staleSlow      = 15 * time.Second
	sweepInterval  = time.Second
	// readWhileConnectAway: a socket whose next connect is further away than
	// this (the batched reads' minimum interval) has its watches read in
	// batches meanwhile.
	readWhileConnectAway = time.Second
	refusedDelay         = 2 * time.Second
	// While a socket has waiters it sends one ping after pingAfter of silence;
	// no frame within pongDeadline of the ping means the socket is dead.
	pingAfter    = 5 * time.Second
	pongDeadline = 10 * time.Second
	// fallbackDelay is how long a socket's waiters are read in batches after
	// three failed connects before the socket is tried again.
	fallbackDelay = time.Minute
	// The server's subscribe budget per socket: ids per second, and the burst.
	subscribeRate  = 8000
	subscribeBurst = 32000
	maxTimer       = 2147483647 * time.Millisecond
)

// ClientRules are the protocol constants the hub follows, for drift tests
// against the contract.
var ClientRules = struct {
	PingAfter, PongDeadline, FallbackDelay time.Duration
	FailedConnects, MaxFrameIDs            int
	SubscribeRate, SubscribeBurst          int
	BackoffBase, BackoffCap                time.Duration
}{
	PingAfter: pingAfter, PongDeadline: pongDeadline, FallbackDelay: fallbackDelay,
	FailedConnects: failedConnects, MaxFrameIDs: maxFrameIDs,
	SubscribeRate: subscribeRate, SubscribeBurst: subscribeBurst,
	BackoffBase: backoffBase, BackoffCap: backoffCap,
}

type clock interface {
	Now() time.Time
	NewTimer(time.Duration) timer
	// NewTimerAt fires at an absolute instant: a deadline computed under the
	// hub lock stays exact however late the timer is armed.
	NewTimerAt(time.Time) timer
}

type timer interface {
	C() <-chan time.Time
	Stop() bool
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }
func (wallClock) NewTimer(d time.Duration) timer {
	return wallTimer{time.NewTimer(d)}
}

func (wallClock) NewTimerAt(at time.Time) timer {
	return wallTimer{time.NewTimer(time.Until(at))}
}

type wallTimer struct{ *time.Timer }

func (t wallTimer) C() <-chan time.Time { return t.Timer.C }

func (h *Hub[T]) jitter(d time.Duration) time.Duration {
	return time.Duration(float64(d) * (0.9 + 0.2*h.random()))
}

const (
	backoffBase    = 250 * time.Millisecond
	backoffCap     = 30 * time.Second
	failedConnects = 3
)

func (h *Hub[T]) backoff(attempt int) time.Duration {
	window := backoffBase * time.Duration(1<<min(attempt, 7))
	return time.Duration(float64(min(window, backoffCap)) * h.random())
}

// mintRefusedDelay is the wait after a refused mint or upgrade (contract
// mint_refused): the larger of the retry hint lengthened by a random 0-20% and
// a full-jitter draw of the reconnect back-off, so a fleet refused together
// does not retry together.
func (h *Hub[T]) mintRefusedDelay(retryAfter time.Duration, refusals int) time.Duration {
	// Saturate rather than wrap: a hint near the largest duration stays the
	// largest duration, never an early retry.
	jitter := time.Duration(float64(retryAfter) * 0.2 * h.random())
	hinted := retryAfter
	if jitter > 0 && retryAfter > math.MaxInt64-jitter {
		hinted = math.MaxInt64
	} else {
		hinted += jitter
	}
	return max(hinted, h.backoff(refusals))
}

// fallbackRetryDelay is the wait before a socket is tried again after three
// failed connects (contract fallback.socket_retry_s), lengthened by a random
// 0-20%, never shortened.
func (h *Hub[T]) fallbackRetryDelay() time.Duration {
	return fallbackDelay + time.Duration(float64(fallbackDelay)*0.2*h.random())
}
