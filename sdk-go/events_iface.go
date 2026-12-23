// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"time"

	"go.daytona.com/sdk/v2/internal/events"
)

type stateObservation struct {
	State    SandboxState
	RawState string
	Reason   string
	At       time.Time
	// NotFound is a terminal disappearance, not a sandbox state observation.
	NotFound bool
	// Held is the state the source already held when the wait registered,
	// replayed to it, rather than a frame received since.
	Held bool
	// Answered is when the subscribe a snapshot answers was sent (zero for an
	// event or a held state).
	Answered time.Time
	// Version is the frame's version: with RawState, it names one report.
	Version float64
	// Wake is what the frame or read says about a pending start, resume or
	// restart: judged only by a wait that has a wake fence (sandbox_wake.go).
	Wake wakeObservation
	// takenAt is the handle's observation count once it took this read
	// (Sandbox.observations); zero for one it did not take.
	takenAt uint64
	// fullRead: the handle took it from a whole GET /sandboxes/{id}, which
	// carries the macOS boot mode and reservation (readAfterTarget).
	fullRead bool
}

// watch's release is idempotent. A nil channel means no event source is
// available: lifecycle code must use API reads. The hub owns channel closure.
// A non-nil channel requires liveness with non-nil Frame and Jitter functions.
type sandboxStateSource interface {
	watch(ctx context.Context, sandboxID, region string) (<-chan stateObservation, func(), events.WatchLiveness)
}

type noopStateSource struct{}

func (noopStateSource) watch(context.Context, string, string) (<-chan stateObservation, func(), events.WatchLiveness) {
	return nil, func() {}, events.WatchLiveness{}
}
