// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"time"

	"go.daytona.com/sdk/v2/internal/gen/api"
)

// ProcessExitActionKind is what a process exit action does to the sandbox once
// the process exits.
type ProcessExitActionKind string

const (
	// ProcessExitActionDelete deletes the sandbox.
	ProcessExitActionDelete ProcessExitActionKind = "delete"
	// ProcessExitActionStop stops the sandbox.
	ProcessExitActionStop ProcessExitActionKind = "stop"
	// ProcessExitActionPause pauses the sandbox.
	ProcessExitActionPause ProcessExitActionKind = "pause"
	// ProcessExitActionKindUnknown is an action this release does not know;
	// ProcessExitAction.RawAction holds the wire value.
	ProcessExitActionKindUnknown ProcessExitActionKind = "unknown"
)

// ProcessExitActionStatus is how far a process exit action has come.
type ProcessExitActionStatus string

const (
	// ProcessExitActionStatusUnset means no process exit action is armed.
	ProcessExitActionStatusUnset ProcessExitActionStatus = "unset"
	// ProcessExitActionStatusArmed means the process runs, or it has exited and
	// the delay has not elapsed yet.
	ProcessExitActionStatusArmed ProcessExitActionStatus = "armed"
	// ProcessExitActionStatusFired means the process exited and the delay
	// elapsed; the action is being run.
	ProcessExitActionStatusFired ProcessExitActionStatus = "fired"
	// ProcessExitActionStatusUnknown is a status this release does not know;
	// ProcessExitAction.RawStatus holds the wire value.
	ProcessExitActionStatusUnknown ProcessExitActionStatus = "unknown"
)

// MaxProcessExitActionDelay is the longest Delay a process exit action takes.
const MaxProcessExitActionDelay = 24 * time.Hour

// CreateProcessExitActionOptions names a process running in the sandbox and
// what to do with the sandbox when it exits.
type CreateProcessExitActionOptions struct {
	// PID is the id of a process running in the sandbox (ProcessInfo.PID of a
	// started process), from 1 to 2147483647.
	PID int
	// Action is ProcessExitActionDelete, ProcessExitActionStop or
	// ProcessExitActionPause.
	Action ProcessExitActionKind
	// Delay waits this long after the process exits before the action runs: a
	// whole number of seconds from 0 to MaxProcessExitActionDelay.
	Delay time.Duration
}

// ProcessExitAction is a sandbox's process exit action. Every field but Status
// and RawStatus is zero when Status is ProcessExitActionStatusUnset.
type ProcessExitAction struct {
	Status    ProcessExitActionStatus
	RawStatus string
	// ID is the value CancelProcessExitAction takes as IfMatch.
	ID        string
	PID       int
	Action    ProcessExitActionKind
	RawAction string
	Delay     time.Duration
	// CreatedAt is zero for an action armed in another sandbox whose memory
	// this one was restored from.
	CreatedAt time.Time
}

// CreateProcessExitAction deletes, stops or pauses the sandbox when one of its
// processes exits. The action is armed with the client's credential, from
// outside the sandbox: nothing is placed inside it. A delete action also needs
// the permission to delete the sandbox. Stop and pause need a persistent sandbox
// (pause: Linux, without volumes); on a sandbox with zero data retention they
// return ErrFeatureNotEnabled.
//
// A sandbox holds one process exit action at a time: arming another returns
// ErrConflict (cancel the current one first). The sandbox must be running; one
// that is not, or that does not support process exit actions yet, returns
// ErrConflict too. A sandbox class without them (macOS), or pause outside
// Linux, returns ErrNotSupportedForClass, and a PID that is not a running
// process returns ErrBadRequest. The process is tracked by its identity, not its number: a
// later process that reuses the PID does not keep the action from firing.
// After ErrServiceUnavailable the action may have been armed anyway: read it
// with GetProcessExitAction before arming again.
func (s *Sandbox) CreateProcessExitAction(
	ctx context.Context, opts *CreateProcessExitActionOptions,
) (*ProcessExitAction, error) {
	body, err := processExitActionBody(opts)
	if err != nil {
		return nil, err
	}
	var raw JSONValue
	err = s.processExitActionRequest(ctx, apiRequest{Method: http.MethodPost, Body: body, Result: &raw})
	if err != nil {
		return nil, err
	}
	return parseProcessExitAction(raw)
}

// GetProcessExitAction reads the sandbox's process exit action; its Status is
// ProcessExitActionStatusUnset when none is armed.
func (s *Sandbox) GetProcessExitAction(ctx context.Context) (*ProcessExitAction, error) {
	var raw JSONValue
	if err := s.processExitActionRequest(ctx, apiRequest{Method: http.MethodGet, Result: &raw}); err != nil {
		return nil, err
	}
	return parseProcessExitAction(raw)
}

// CancelProcessExitAction cancels the sandbox's process exit action before it
// fires.
//
// With nil options or an empty IfMatch, the armed action is read first and
// cancelled; none armed returns ErrNotFound. The read needs read:sandboxes too. With IfMatch set to the action's
// ID, only that action is cancelled: another one armed since returns
// ErrStaleProcessExitAction and stays armed, which can also happen without
// IfMatch when another action is armed between the read and the cancel. An
// IfMatch that is not printable ASCII, or has leading or trailing spaces,
// returns ErrBadRequest before any request; the API answers any other value
// that is not an action ID with ErrBadRequest.
//
// None armed returns ErrNotFound; one that has already fired returns
// ErrConflict. Cancelling a delete action, or one with a zero CreatedAt, also
// needs the permission to delete the sandbox.
func (s *Sandbox) CancelProcessExitAction(ctx context.Context, opts *IfMatchOptions) error {
	var ifMatch string
	if opts != nil {
		ifMatch = opts.IfMatch
	}
	if ifMatch == "" {
		current, err := s.GetProcessExitAction(ctx)
		if err != nil {
			return err
		}
		if current.Status == ProcessExitActionStatusUnset {
			return newSDKError(CodeNotFound, http.StatusNotFound, "the sandbox has no process exit action")
		}
		if headerText(current.ID, "id") != nil {
			return badRequest("process exit action response has an id that cannot be sent as If-Match")
		}
		ifMatch = current.ID
	} else if err := headerText(ifMatch, "IfMatch"); err != nil {
		return err
	}
	return s.processExitActionRequest(ctx, apiRequest{
		Method: http.MethodDelete, Headers: http.Header{"If-Match": {ifMatch}},
	})
}

func (s *Sandbox) processExitActionRequest(ctx context.Context, request apiRequest) error {
	segment, err := pathSegment(s.id)
	if err != nil {
		return err
	}
	request.Path = "/sandboxes/" + segment + "/process-exit-action"
	return s.client.api().do(ctx, request)
}

func processExitActionBody(opts *CreateProcessExitActionOptions) (api.CreateSandboxProcessExitActionRequest, error) {
	var body api.CreateSandboxProcessExitActionRequest
	if opts == nil {
		return body, badRequest("CreateProcessExitActionOptions is required")
	}
	if opts.PID < 1 || opts.PID > math.MaxInt32 {
		return body, badRequest("PID must be a process ID from 1 to 2147483647")
	}
	kind := api.ProcessExitActionKind(opts.Action)
	if !kind.Valid() {
		return body, badRequest("Action must be ProcessExitActionDelete, ProcessExitActionStop or " +
			"ProcessExitActionPause")
	}
	if opts.Delay < 0 || opts.Delay > MaxProcessExitActionDelay || opts.Delay%time.Second != 0 {
		return body, badRequest("Delay must be a whole number of seconds from 0 to 86400")
	}
	delay := int64(opts.Delay / time.Second)
	body.Pid, body.Action, body.DelaySeconds = int32(opts.PID), kind, &delay
	return body, nil
}

func parseProcessExitAction(raw JSONValue) (*ProcessExitAction, error) {
	object, err := parseObject(raw, "process exit action")
	if err != nil {
		return nil, err
	}
	var result ProcessExitAction
	if result.RawStatus, err = field[string](object, "status", true); err != nil {
		return nil, err
	}
	if err = checkUnsetProcessExitAction(object, result.RawStatus); err != nil {
		return nil, err
	}
	result.Status = ProcessExitActionStatusUnknown
	if api.ProcessExitActionStatus(result.RawStatus).Valid() {
		result.Status = ProcessExitActionStatus(result.RawStatus)
	}
	if result.ID, err = field[string](object, "id", false); err != nil {
		return nil, err
	}
	action, err := field[*string](object, "action", false)
	if err != nil {
		return nil, err
	}
	if action != nil {
		result.RawAction = *action
		result.Action = ProcessExitActionKindUnknown
		if api.ProcessExitActionKind(result.RawAction).Valid() {
			result.Action = ProcessExitActionKind(result.RawAction)
		}
	}
	pid, err := processInt32(object, "pid")
	if err != nil {
		return nil, err
	}
	if pid != nil {
		result.PID = *pid
	}
	if result.Delay, err = processExitActionDelay(object); err != nil {
		return nil, err
	}
	if result.CreatedAt, err = timestampField(object, "created_at"); err != nil {
		return nil, err
	}
	return &result, nil
}

// checkUnsetProcessExitAction refuses an unset action that carries any other
// field: the contract sends them all as null when nothing is armed.
func checkUnsetProcessExitAction(object jsonObject, status string) error {
	if status != string(ProcessExitActionStatusUnset) {
		return nil
	}
	for _, name := range []string{"id", "pid", "action", "delay_seconds", "created_at"} {
		if present(object[name]) {
			return badRequest("process exit action response has status unset with a " + name)
		}
	}
	return nil
}

func processExitActionDelay(object jsonObject) (time.Duration, error) {
	delay, err := sandboxOptionalInteger(object, "delay_seconds")
	if err != nil || delay == nil {
		return 0, err
	}
	if *delay < 0 || *delay > math.MaxInt64/int64(time.Second) {
		return 0, badRequest("response field delay_seconds must be from 0 to " +
			strconv.FormatInt(math.MaxInt64/int64(time.Second), 10))
	}
	return time.Duration(*delay) * time.Second, nil
}
