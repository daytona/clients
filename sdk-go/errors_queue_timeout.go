// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// QueueTimeoutError reports work the platform accepted but could not place
// on capacity before its deadline. It is the narrower catch inside
// *SandboxTerminalStateError for "retry, or fail over to another region":
// errors.As matches both *QueueTimeoutError and *SandboxTerminalStateError,
// errors.Is matches ErrConflict (409, CONFLICT, source SDK) and also
// ErrTimeout.
//
// A create (Create, CreateFromSnapshot, CreateFromBuild's sandbox step,
// CreateGPU, CreateMacOS and CreateWindows) returns it when the sandbox was never placed
// before its CreateTimeout: Operation is "create", State is error, RawState
// failed and Reason queue_timed_out. The sandbox stays readable as failed for
// a day; a retry with the same idempotency key within one hour of the timeout
// returns that same failed sandbox (and this error again), so retry elsewhere
// with a new key, or delete it first. A create that was placed but did not
// boot in time returns *SandboxTerminalStateError with Reason boot_timed_out
// instead.
//
// Start, Resume and Restart return it when no capacity took the wake before
// its QueueTimeout: Operation names the call, State is the resting state the
// sandbox is back in (stopped, or paused for a resume) with its data intact,
// and Reason is the server's explanation (QUEUE_TIMEOUT when it gave none).
type QueueTimeoutError struct {
	*SandboxTerminalStateError
	// TimeoutAt is the deadline that passed: the create's create_timeout_at,
	// or the wake's start_timeout_at from the accepted request. Zero when
	// the server did not report it.
	TimeoutAt time.Time
}

// Error describes the queue timeout, even when SandboxTerminalStateError is nil.
func (e *QueueTimeoutError) Error() string {
	if e.SandboxTerminalStateError == nil {
		return "daytona: sandbox timed out in the queue"
	}
	return e.SandboxTerminalStateError.Error()
}

// Unwrap exposes the *SandboxTerminalStateError, or nil when absent.
func (e *QueueTimeoutError) Unwrap() error {
	if e.SandboxTerminalStateError == nil {
		return nil
	}
	return e.SandboxTerminalStateError
}

// Is reports ErrTimeout: a queue timeout is also a timeout. Every other
// category and code is matched through the wrapped conflict error.
func (e *QueueTimeoutError) Is(target error) bool {
	category, ok := target.(errorCategory)
	return ok && category == ErrTimeout
}

// createQueueTimedOut is the sandbox error a create that was never placed
// before its create deadline reports.
const createQueueTimedOut = "queue_timed_out"

// lastErrorQueueTimeout is the SandboxLastError of a wake that no capacity
// took before its deadline; wakeCauseTimedOut is the event cause that reports it.
const (
	lastErrorQueueTimeout = "QUEUE_TIMEOUT"
	wakeCauseTimedOut     = "start_timed_out"
)

func createQueueTimeoutError(id string, timeoutAt time.Time) *QueueTimeoutError {
	return &QueueTimeoutError{
		SandboxTerminalStateError: &SandboxTerminalStateError{
			SDKError: newSDKError("CONFLICT", 409,
				"create of sandbox "+id+" timed out in the queue ("+createQueueTimedOut+")"),
			SandboxID: id, State: SandboxStateError, RawState: "failed",
			Reason: createQueueTimedOut, Operation: "create",
		},
		TimeoutAt: timeoutAt,
	}
}

func wakeQueueTimeoutError(
	action, id string, state SandboxState, raw, reason string, timeoutAt time.Time,
) *QueueTimeoutError {
	if reason == "" {
		reason = lastErrorQueueTimeout
	}
	return &QueueTimeoutError{
		SandboxTerminalStateError: &SandboxTerminalStateError{
			SDKError: newSDKError("CONFLICT", 409,
				action+" of sandbox "+id+" timed out in the queue; the sandbox is "+string(state)),
			SandboxID: id, State: state, RawState: raw, Reason: reason, Operation: action,
		},
		TimeoutAt: timeoutAt,
	}
}
