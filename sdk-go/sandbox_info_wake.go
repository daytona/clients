// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// SandboxLastError is why the last start or resume a sandbox accepted ended
// without running it. Unknown server values are SandboxLastErrorUnknown, with
// the server's string in SandboxInfo.RawLastError.
type SandboxLastError string

const (
	// SandboxLastErrorUnknown is a reason this SDK does not know; see RawLastError.
	SandboxLastErrorUnknown SandboxLastError = "unknown"
	// SandboxLastErrorQueueTimeout means no capacity took the start or resume
	// before its deadline: the sandbox is back at rest (stopped, or paused for
	// a resume) with its data intact.
	SandboxLastErrorQueueTimeout SandboxLastError = lastErrorQueueTimeout
)

func sandboxLastError(raw string) SandboxLastError {
	switch raw {
	case "":
		return ""
	case lastErrorQueueTimeout:
		return SandboxLastErrorQueueTimeout
	default:
		return SandboxLastErrorUnknown
	}
}

// wakeObservation is what an observation says about a pending start, resume
// or restart: the sandbox's version, start_pending, last_error and, on an
// events frame, its cause. Absent fields are unknown.
type wakeObservation struct {
	version      int64
	versionKnown bool
	// startPending is nil when the observation did not report it.
	startPending *bool
	lastError    string
	// lastErrorSent: an events frame carried last_error (null included).
	lastErrorSent bool
	cause         string
}

// sandboxWakeFields reads version, start_pending, last_error and
// start_timeout_at from a sandbox response.
func sandboxWakeFields(object jsonObject, result *sandboxObservation) error {
	info := &result.info
	if present(object["version"]) {
		version, err := integerField(object, "version", false)
		if err != nil {
			return err
		}
		if version < 0 {
			return badRequest("response field version must be a non-negative int64")
		}
		result.wake.version, result.wake.versionKnown = version, true
	}
	if present(object["start_pending"]) {
		pending, err := field[bool](object, "start_pending", true)
		if err != nil {
			return err
		}
		info.StartPending = pending
		result.wake.startPending = &pending
	}
	lastError, err := field[string](object, "last_error", false)
	if err != nil {
		return err
	}
	info.RawLastError, info.LastError = lastError, sandboxLastError(lastError)
	result.wake.lastError = lastError
	info.StartTimeoutAt, err = timestampField(object, "start_timeout_at")
	return err
}

// mergeBatchWake takes a batched read's wake fields. An item from a server
// that reports them (it carries version or start_pending) describes the
// current wake: an absent start_pending is false, an absent last_error or
// start_timeout_at none. An item from an older server keeps the handle's.
func mergeBatchWake(out *SandboxInfo, item sandboxObservation) {
	if !item.carried["version"] && !item.carried["start_pending"] {
		return
	}
	fresh := item.info
	out.StartPending = fresh.StartPending
	out.LastError, out.RawLastError = fresh.LastError, fresh.RawLastError
	out.StartTimeoutAt = fresh.StartTimeoutAt
}

// observeWakeFrame records what an events frame says about the wake: a
// start_pending it carries replaces the handle's (false also clears the
// deadline), and so does a last_error it carries (null clears it).
func observeWakeFrame(info *SandboxInfo, outcome stateObservation) {
	if pending := outcome.Wake.startPending; pending != nil {
		info.StartPending = *pending
		if !*pending {
			info.StartTimeoutAt = time.Time{}
		}
	}
	if outcome.Wake.lastErrorSent {
		info.RawLastError = outcome.Wake.lastError
		info.LastError = sandboxLastError(outcome.Wake.lastError)
	}
}
