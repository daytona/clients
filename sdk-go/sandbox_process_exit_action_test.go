// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const processExitActionTestPath = "/sandboxes/sbx/process-exit-action"

func TestCreateProcessExitActionSendsOptionsAndParsesCreatedAction(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		body  string
	}{
		{"default", 0, `{"pid":42,"action":"stop"}`},
		{"explicit", 24 * time.Hour, `{"pid":42,"action":"stop","delay_seconds":86400}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST " + processExitActionTestPath: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("ETag", `"action-1"`)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusCreated)
					writeJSON(t, w, JSONValue(`{"id":"action-1","pid":42,"action":"stop","delay_seconds":0,
						"status":"armed","created_at":"2026-01-01T00:00:00Z","future_field":true}`))
				},
			})
			sandbox := newMutatorSandbox(t, fake)

			result, err := sandbox.CreateProcessExitAction(t.Context(), &CreateProcessExitActionOptions{
				PID: 42, Action: ProcessExitActionStop, Delay: tc.delay,
			})

			require.NoError(t, err)
			pid, delay := 42, int64(0)
			require.Equal(t, &ProcessExitAction{
				ID: "action-1", PID: &pid, Action: ProcessExitActionStop, DelaySeconds: &delay,
				Status: ProcessExitActionArmed, RawAction: "stop", RawStatus: "armed",
				CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			}, result)
			requests := fake.requests()
			require.Len(t, requests, 1)
			require.JSONEq(t, tc.body, string(requests[0].Body))
			require.Equal(t, "application/json", requests[0].Header.Get("Content-Type"))
		})
	}
}

func TestGetProcessExitActionReadsUnsetWithoutETag(t *testing.T) {
	for _, body := range []JSONValue{
		JSONValue(`{"status":"unset"}`),
		JSONValue(`{"status":"unset","id":null,"pid":null,"action":null,"delay_seconds":null,"created_at":null}`),
	} {
		fake := newFakeServer(t, map[string]http.HandlerFunc{
			"GET " + processExitActionTestPath: jsonHandler(t, body),
		})
		sandbox := newMutatorSandbox(t, fake)

		result, err := sandbox.GetProcessExitAction(t.Context())

		require.NoError(t, err)
		require.Equal(t, &ProcessExitAction{Status: ProcessExitActionUnset, RawStatus: "unset"}, result)
		require.Len(t, fake.requests(), 1)
		require.Empty(t, fake.requests()[0].Body)
	}
}

func TestGetProcessExitActionPreservesFutureEnums(t *testing.T) {
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET " + processExitActionTestPath: jsonHandler(t, JSONValue(`{"status":"future-status","action":"future-action"}`)),
	})
	sandbox := newMutatorSandbox(t, fake)

	result, err := sandbox.GetProcessExitAction(t.Context())

	require.NoError(t, err)
	require.Equal(t, &ProcessExitAction{
		Status: ProcessExitActionStatusUnknown, RawStatus: "future-status",
		Action: ProcessExitActionKindUnknown, RawAction: "future-action",
	}, result)
}

func TestGetProcessExitActionRejectsMalformedResponses(t *testing.T) {
	for name, body := range map[string]JSONValue{
		"missing status":    JSONValue(`{}`),
		"non-string status": JSONValue(`{"status":12}`),
		"non-integer pid":   JSONValue(`{"status":"armed","pid":true}`),
		"invalid timestamp": JSONValue(`{"status":"armed","created_at":"2026-01-01"}`),
		"negative delay":    JSONValue(`{"status":"armed","delay_seconds":-1}`),
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET " + processExitActionTestPath: jsonHandler(t, body),
			})
			sandbox := newMutatorSandbox(t, fake)

			_, err := sandbox.GetProcessExitAction(t.Context())

			require.ErrorIs(t, err, ErrBadRequest)
		})
	}
}

func TestCancelProcessExitActionSendsVerbatimIfMatch(t *testing.T) {
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"DELETE " + processExitActionTestPath: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		},
	})
	sandbox := newMutatorSandbox(t, fake)

	err := sandbox.CancelProcessExitAction(t.Context(), &IfMatchOptions{IfMatch: `"action-1"`})

	require.NoError(t, err)
	requests := fake.requests()
	require.Len(t, requests, 1)
	require.Equal(t, `"action-1"`, requests[0].Header.Get("If-Match"))
	require.Empty(t, requests[0].Body)
}

func TestCancelProcessExitActionPreservesPreconditionErrors(t *testing.T) {
	for _, tc := range []struct {
		code     string
		status   int
		sentinel error
		category error
	}{
		{CodeStaleProcessExitAction, http.StatusPreconditionFailed, ErrStaleProcessExitAction, ErrPreconditionFailed},
		{CodeIfMatchRequired, http.StatusPreconditionRequired, ErrIfMatchRequired, ErrPreconditionRequired},
	} {
		t.Run(tc.code, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"DELETE " + processExitActionTestPath: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					writeJSON(t, w, map[string]string{"code": tc.code, "source": "DAYTONA_API", "message": "refused"})
				},
			})
			sandbox := newMutatorSandbox(t, fake)

			err := sandbox.CancelProcessExitAction(t.Context(), &IfMatchOptions{IfMatch: "action-1"})

			require.ErrorIs(t, err, tc.sentinel)
			require.ErrorIs(t, err, tc.category)
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestCreateProcessExitActionRejectsInvalidOptionsBeforeIO(t *testing.T) {
	for name, opts := range map[string]*CreateProcessExitActionOptions{
		"missing":    nil,
		"bad action": {PID: 42, Action: "restart"},
		"fraction":   {PID: 42, Action: ProcessExitActionStop, Delay: time.Millisecond},
		"too long":   {PID: 42, Action: ProcessExitActionStop, Delay: 24*time.Hour + time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeServer(t, nil)
			sandbox := newMutatorSandbox(t, fake)

			_, err := sandbox.CreateProcessExitAction(t.Context(), opts)

			require.ErrorIs(t, err, ErrBadRequest)
			require.Empty(t, fake.requests())
		})
	}
}
