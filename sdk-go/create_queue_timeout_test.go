// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const createDeadline = "2026-12-23T00:00:00Z"

func requireCreateQueueTimeout(t *testing.T, err error, id string) {
	t.Helper()
	var queued *QueueTimeoutError
	require.ErrorAs(t, err, &queued)
	require.EqualError(t, err,
		"daytona: create of sandbox "+id+" timed out in the queue (queue_timed_out) (CONFLICT, HTTP 409)")
	deadline, parseErr := time.Parse(time.RFC3339, createDeadline)
	require.NoError(t, parseErr)
	require.True(t, deadline.Equal(queued.TimeoutAt))
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, "create", terminal.Operation)
	require.Equal(t, id, terminal.SandboxID)
	require.Equal(t, SandboxStateError, terminal.State)
	require.Equal(t, "failed", terminal.RawState)
	require.Equal(t, "queue_timed_out", terminal.Reason)
	require.ErrorIs(t, err, ErrTimeout)
	require.ErrorIs(t, err, ErrConflict)
}

func TestCreate_whenTheResponseTimedOutInTheQueue_returnsQueueTimeoutError(t *testing.T) {
	for _, route := range terminalCreateCases() {
		for _, wait := range []time.Duration{NoWait, time.Minute} {
			t.Run(route.name+"/"+wait.String(), func(t *testing.T) {
				// Given a create (or its idempotent replay) the queue gave up on.
				fake := newFakeServer(t, terminalCreateRoutes(t, route, map[string]any{
					"id": "created", "status": "failed", "error": "queue_timed_out",
					"create_timeout_at": createDeadline,
				}))
				client := newTestClient(t, fake.Server)
				for range 2 {
					// When
					sandbox, err := route.call(t.Context(), client, &CreateFromSnapshotOptions{
						Wait: wait, IdempotencyKey: "same-key",
					})
					// Then
					require.NotNil(t, sandbox)
					requireCreateQueueTimeout(t, err, "created")
				}
				creates := 0
				for _, request := range fake.requests() {
					if request.Method == http.MethodPost && request.Path == route.path {
						creates++
						require.Equal(t, "same-key", request.Header.Get("Idempotency-Key"))
					}
				}
				require.Equal(t, 2, creates)
			})
		}
	}
}

func TestCreate_whenTheWaitSeesTheQueueTimeOut_returnsQueueTimeoutError(t *testing.T) {
	// Given a queued create that a read then shows failed in the queue.
	detail := sandboxFixture("created")
	detail["status"], detail["error"], detail["create_timeout_at"] = "failed", "queue_timed_out", createDeadline
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]any{
			"id": "created", "status": "queued", "create_timeout_at": createDeadline,
		}),
		"GET /sandboxes/created": jsonHandler(t, detail),
	})
	// When
	sandbox, err := newTestClient(t, fake.Server).Create(t.Context(), "", &CreateOptions{Wait: time.Minute})
	// Then
	require.NotNil(t, sandbox)
	requireCreateQueueTimeout(t, err, "created")
}

func TestCreate_whenItFailsForAnotherReason_isNotAQueueTimeout(t *testing.T) {
	for _, reason := range []string{"boot_timed_out", "image_build_timed_out"} {
		t.Run(reason, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes": jsonHandler(t, map[string]any{"id": "created", "status": "failed", "error": reason}),
			})
			// When
			_, err := newTestClient(t, fake.Server).Create(t.Context(), "", &CreateOptions{Wait: NoWait})
			// Then
			var terminal *SandboxTerminalStateError
			require.ErrorAs(t, err, &terminal)
			require.Equal(t, reason, terminal.Reason)
			var queued *QueueTimeoutError
			require.NotErrorAs(t, err, &queued)
			require.NotErrorIs(t, err, ErrTimeout)
		})
	}
}

func TestQueueTimeoutError_whenEmpty_staysUsable(t *testing.T) {
	empty := &QueueTimeoutError{}
	require.Equal(t, "daytona: sandbox timed out in the queue", empty.Error())
	require.NoError(t, empty.Unwrap())
	require.ErrorIs(t, empty, ErrTimeout)
	require.NotErrorIs(t, empty, ErrConflict)
	require.NotErrorAs(t, empty, new(*SandboxTerminalStateError))
}
