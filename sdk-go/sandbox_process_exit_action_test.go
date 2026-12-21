// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.daytona.com/sdk/v2/internal/gen/api"
)

const processExitActionID = "0123456789abcdef0123456789abcdef"

func armedProcessExitAction() map[string]any {
	return map[string]any{
		"id": processExitActionID, "pid": 4242, "action": "delete", "delay_seconds": 30,
		"status": "armed", "created_at": "2026-12-18T08:00:00Z",
	}
}

func processExitActionResponse(t *testing.T, status int, body any) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		writeJSON(t, w, body)
	}
}

func TestCreateProcessExitActionSendsTheProcessAndAction(t *testing.T) {
	// Given a sandbox whose API arms the action.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusCreated, armedProcessExitAction()),
	})
	sandbox := newMutatorSandbox(t, fake)
	// When a delete is armed on a process with a delay.
	armed, err := sandbox.createProcessExitAction(t.Context(), &createProcessExitActionOptions{
		PID: 4242, Action: processExitActionDelete, Delay: 30 * time.Second,
	})
	// Then the body names them and the armed action comes back.
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
	require.Equal(t, map[string]any{"pid": float64(4242), "action": "delete", "delay_seconds": float64(30)}, body)
	require.Equal(t, &processExitAction{
		Status: processExitActionStatusArmed, RawStatus: "armed", ID: processExitActionID, PID: 4242,
		Action: processExitActionDelete, RawAction: "delete", Delay: 30 * time.Second,
		CreatedAt: time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC),
	}, armed)
}

func TestCreateProcessExitActionSendsAZeroDelayByDefault(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusCreated, armedProcessExitAction()),
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	_, err := sandbox.createProcessExitAction(t.Context(), &createProcessExitActionOptions{PID: 7, Action: processExitActionStop})
	// Then
	require.NoError(t, err)
	require.JSONEq(t, `{"pid":7,"action":"stop","delay_seconds":0}`, string(fake.requests()[0].Body))
}

func TestGetProcessExitActionReadsAnUnsetAction(t *testing.T) {
	// Given a sandbox with nothing armed.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusOK, map[string]any{
			"id": nil, "pid": nil, "action": nil, "delay_seconds": nil, "status": "unset", "created_at": nil,
		}),
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	current, err := sandbox.getProcessExitAction(t.Context())
	// Then every field but the status is zero.
	require.NoError(t, err)
	require.Equal(t, &processExitAction{Status: processExitActionStatusUnset, RawStatus: "unset"}, current)
}

func TestGetProcessExitActionKeepsUnknownValuesRaw(t *testing.T) {
	// Given a newer API's action and status.
	body := armedProcessExitAction()
	body["action"], body["status"], body["created_at"] = "hibernate", "cooling", nil
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusOK, body),
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	current, err := sandbox.getProcessExitAction(t.Context())
	// Then
	require.NoError(t, err)
	require.Equal(t, processExitActionKindUnknown, current.Action)
	require.Equal(t, "hibernate", current.RawAction)
	require.Equal(t, processExitActionStatusUnknown, current.Status)
	require.Equal(t, "cooling", current.RawStatus)
	require.True(t, current.CreatedAt.IsZero())
}

func TestGetProcessExitActionReadsAnEmptyActionAsUnknown(t *testing.T) {
	// Given an action string this release does not know, empty included.
	body := armedProcessExitAction()
	body["action"] = ""
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusOK, body),
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	current, err := sandbox.getProcessExitAction(t.Context())
	// Then it reads as unknown, as in Python and TypeScript.
	require.NoError(t, err)
	require.Equal(t, processExitActionKindUnknown, current.Action)
	require.Empty(t, current.RawAction)
}

func TestGetProcessExitActionRefusesAResponseThatBreaksTheContract(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"no status":        func(body map[string]any) { delete(body, "status") },
		"null status":      func(body map[string]any) { body["status"] = nil },
		"string pid":       func(body map[string]any) { body["pid"] = "4242" },
		"pid above int32":  func(body map[string]any) { body["pid"] = int64(math.MaxInt32) + 1 },
		"negative delay":   func(body map[string]any) { body["delay_seconds"] = -1 },
		"bad created_at":   func(body map[string]any) { body["created_at"] = "yesterday" },
		"numeric action":   func(body map[string]any) { body["action"] = 1 },
		"delay overflowed": func(body map[string]any) { body["delay_seconds"] = int64(math.MaxInt64) },
		"unset with an id": func(body map[string]any) { body["status"] = "unset" },
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			body := armedProcessExitAction()
			change(body)
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusOK, body),
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			_, err := sandbox.getProcessExitAction(t.Context())
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
		})
	}
}

func TestCancelProcessExitActionSendsTheIDAsIfMatch(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"DELETE /sandboxes/sbx/process-exit-action": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		},
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	err := sandbox.cancelProcessExitAction(t.Context(), &IfMatchOptions{IfMatch: processExitActionID})
	// Then
	require.NoError(t, err)
	require.Len(t, fake.requests(), 1)
	require.Equal(t, processExitActionID, fake.requests()[0].Header.Get("If-Match"))
}

func TestCancelProcessExitActionWithoutIfMatchCancelsTheArmedAction(t *testing.T) {
	for name, opts := range map[string]*IfMatchOptions{"nil options": nil, "empty IfMatch": {}} {
		t.Run(name, func(t *testing.T) {
			// Given an armed action.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusOK, armedProcessExitAction()),
				"DELETE /sandboxes/sbx/process-exit-action": func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				},
			})
			sandbox := newMutatorSandbox(t, fake)
			// When it is cancelled without an ID.
			err := sandbox.cancelProcessExitAction(t.Context(), opts)
			// Then its ID is read first and sent.
			require.NoError(t, err)
			requests := fake.requests()
			require.Len(t, requests, 2)
			require.Equal(t, http.MethodGet, requests[0].Method)
			require.Equal(t, http.MethodDelete, requests[1].Method)
			require.Equal(t, processExitActionID, requests[1].Header.Get("If-Match"))
		})
	}
}

func TestCancelProcessExitActionRefusesAReadIDThatIsNoHeaderValue(t *testing.T) {
	for name, id := range map[string]any{"empty": "", "padded": " id", "control": "id\r\nX-Injected: 1", "null": nil} {
		t.Run(name, func(t *testing.T) {
			// Given an armed action whose ID cannot be sent as a header.
			body := armedProcessExitAction()
			body["id"] = id
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusOK, body),
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			err := sandbox.cancelProcessExitAction(t.Context(), nil)
			// Then no cancel is sent.
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "cannot be sent as If-Match")
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestCancelProcessExitActionWithNothingArmedIsNotFound(t *testing.T) {
	// Given nothing armed.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx/process-exit-action": processExitActionResponse(t, http.StatusOK, map[string]any{"status": "unset"}),
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	err := sandbox.cancelProcessExitAction(t.Context(), nil)
	// Then no cancel is sent.
	require.ErrorIs(t, err, ErrNotFound)
	var failure *Error
	require.ErrorAs(t, err, &failure)
	require.Equal(t, "SDK", failure.Source)
	require.Len(t, fake.requests(), 1)
}

func TestCancelProcessExitActionRefusals(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   error
	}{
		{http.StatusPreconditionFailed, CodeStaleProcessExitAction, ErrStaleProcessExitAction},
		{http.StatusNotFound, "NOT_FOUND", ErrNotFound},
		{http.StatusConflict, "CONFLICT", ErrConflict},
		{http.StatusConflict, CodeNotSupportedForClass, ErrNotSupportedForClass},
	} {
		t.Run(tc.code, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"DELETE /sandboxes/sbx/process-exit-action": processExitActionResponse(t, tc.status, map[string]string{
					"code": tc.code, "source": "DAYTONA_API", "message": "refused",
				}),
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			err := sandbox.cancelProcessExitAction(t.Context(), &IfMatchOptions{IfMatch: processExitActionID})
			// Then the typed error comes back once, without a retry.
			require.ErrorIs(t, err, tc.want)
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestProcessExitActionArgumentsAreCheckedBeforeAnyRequest(t *testing.T) {
	create := func(opts *createProcessExitActionOptions) func(*Sandbox) error {
		return func(sandbox *Sandbox) error {
			_, err := sandbox.createProcessExitAction(t.Context(), opts)
			return err
		}
	}
	cancel := func(opts *IfMatchOptions) func(*Sandbox) error {
		return func(sandbox *Sandbox) error { return sandbox.cancelProcessExitAction(t.Context(), opts) }
	}
	for name, call := range map[string]func(*Sandbox) error{
		"nil options":       create(nil),
		"zero pid":          create(&createProcessExitActionOptions{PID: 0, Action: processExitActionDelete}),
		"negative pid":      create(&createProcessExitActionOptions{PID: -1, Action: processExitActionDelete}),
		"pid above int32":   create(&createProcessExitActionOptions{PID: math.MaxInt32 + 1, Action: processExitActionDelete}),
		"unknown action":    create(&createProcessExitActionOptions{PID: 1, Action: "restart"}),
		"unknown sentinel":  create(&createProcessExitActionOptions{PID: 1, Action: processExitActionKindUnknown}),
		"negative delay":    create(&createProcessExitActionOptions{PID: 1, Action: processExitActionDelete, Delay: -time.Second}),
		"delay above a day": create(&createProcessExitActionOptions{PID: 1, Action: processExitActionDelete, Delay: 24*time.Hour + time.Second}),
		"fractional delay":  create(&createProcessExitActionOptions{PID: 1, Action: processExitActionDelete, Delay: 1500 * time.Millisecond}),
		"leading space":     cancel(&IfMatchOptions{IfMatch: " id"}),
		"header injection":  cancel(&IfMatchOptions{IfMatch: "id\r\nX-Injected: 1"}),
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{})
			sandbox := newMutatorSandbox(t, fake)
			// When
			err := call(sandbox)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			var failure *Error
			require.ErrorAs(t, err, &failure)
			require.Equal(t, "SDK", failure.Source)
			require.Empty(t, fake.requests())
		})
	}
}

func TestProcessExitActionConstantsMatchTheContractEnums(t *testing.T) {
	// The constants are written by hand; the checks read the contract enums.
	require.Equal(t, []api.ProcessExitActionKind{
		api.ProcessExitActionKindDelete, api.ProcessExitActionKindStop, api.ProcessExitActionKindPause,
	}, []api.ProcessExitActionKind{
		api.ProcessExitActionKind(processExitActionDelete), api.ProcessExitActionKind(processExitActionStop),
		api.ProcessExitActionKind(processExitActionPause),
	})
	require.Equal(t, []api.ProcessExitActionStatus{api.Unset, api.Armed, api.Fired}, []api.ProcessExitActionStatus{
		api.ProcessExitActionStatus(processExitActionStatusUnset), api.ProcessExitActionStatus(processExitActionStatusArmed),
		api.ProcessExitActionStatus(processExitActionStatusFired),
	})
}
