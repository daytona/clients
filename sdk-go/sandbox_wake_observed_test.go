// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// lateObservers have the handle take a delayed observation of detail through
// each path that takes wake fields: a read, a batch item, a frame and a
// refresh (which reads served).
func lateObservers() map[string]func(t *testing.T, sandbox *Sandbox, served *map[string]any, detail map[string]any) {
	parse := func(t *testing.T, detail map[string]any) sandboxObservation {
		raw, err := json.Marshal(detail)
		require.NoError(t, err)
		observation, err := parseSandbox(raw)
		require.NoError(t, err)
		return observation
	}
	wait := func(t *testing.T, sandbox *Sandbox) *sandboxWait {
		w, err := sandbox.newWait("stop", []SandboxState{SandboxStateStopped})
		require.NoError(t, err)
		return w
	}
	return map[string]func(t *testing.T, sandbox *Sandbox, served *map[string]any, detail map[string]any){
		"a read": func(t *testing.T, sandbox *Sandbox, _ *map[string]any, detail map[string]any) {
			_, err := wait(t, sandbox).accept(waitReadResult{detail: parse(t, detail)})
			require.NoError(t, err)
		},
		"a batch item": func(t *testing.T, sandbox *Sandbox, _ *map[string]any, detail map[string]any) {
			_, err := wait(t, sandbox).acceptBatchItem(parse(t, detail))
			require.NoError(t, err)
		},
		"a frame": func(t *testing.T, sandbox *Sandbox, _ *map[string]any, detail map[string]any) {
			observation := parse(t, detail)
			wait(t, sandbox).observeWait(stateObservation{
				State: observation.info.State, RawState: observation.info.RawState,
				Version: float64(observation.wake.version), Wake: observation.wake,
			})
		},
		"a refresh": func(t *testing.T, sandbox *Sandbox, served *map[string]any, detail map[string]any) {
			*served = detail
			require.NoError(t, sandbox.Refresh(t.Context()))
		},
	}
}

func lateDetail(status string, version int, fields map[string]any) map[string]any {
	detail := sandboxFixture("sbx")
	detail["status"], detail["version"] = status, version
	for key, value := range fields {
		detail[key] = value
	}
	return detail
}

func TestObservation_olderThanOneTaken_leavesTheWakeFields(t *testing.T) {
	for path, observe := range lateObservers() {
		t.Run(path+" after a stop", func(t *testing.T) {
			// Given a resume accepted at 11, then a stop the handle saw end
			// it: paused at 12 with nothing pending.
			served := &map[string]any{}
			sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(t, w, *served) })
			resume, err := sandbox.newWait("resume", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			resume.submitted = sandbox.noteSubmission()
			resume.fenceWake([]byte(`{"id":"sbx","status":"paused","version":11,"start_pending":true,"start_timeout_at":"` + wakeDeadline + `"}`))
			sandbox.stopAccepted([]byte(`{"id":"sbx","status":"paused"}`), sandbox.noteSubmission())
			*served = lateDetail("paused", 12, map[string]any{"start_pending": false})
			require.NoError(t, sandbox.Refresh(t.Context()))

			// When the resume's delayed read at 11 lands.
			observe(t, sandbox, served, lateDetail("paused", 11, map[string]any{"start_pending": true, "start_timeout_at": wakeDeadline}))

			// Then the handle keeps what 12 showed.
			info := sandbox.Info()
			require.False(t, info.StartPending)
			require.True(t, info.StartTimeoutAt.IsZero())
		})
		t.Run(path+" after a queue timeout", func(t *testing.T) {
			// Given a handle that saw the queue time the start out at 7.
			served := &map[string]any{}
			sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(t, w, *served) })
			*served = lateDetail("stopped", 7, map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"})
			require.NoError(t, sandbox.Refresh(t.Context()))

			// When a delayed read at 6, with the start still pending, lands.
			observe(t, sandbox, served, lateDetail("stopped", 6, map[string]any{"start_pending": true, "last_error": nil, "start_timeout_at": wakeDeadline}))

			// Then the handle keeps the queue timeout.
			info := sandbox.Info()
			require.False(t, info.StartPending)
			require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
			require.Equal(t, "QUEUE_TIMEOUT", info.RawLastError)
			require.Equal(t, time.Time{}, info.StartTimeoutAt)
		})
	}
}
