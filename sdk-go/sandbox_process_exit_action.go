// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"math"
	"net/http"
	"time"

	"go.daytona.com/sdk/v2/internal/gen/api"
)

// ProcessExitActionKind is the sandbox lifecycle action to run on process exit.
type ProcessExitActionKind string

const (
	// ProcessExitActionDelete deletes the sandbox.
	ProcessExitActionDelete ProcessExitActionKind = "delete"
	// ProcessExitActionStop stops the sandbox.
	ProcessExitActionStop ProcessExitActionKind = "stop"
	// ProcessExitActionPause pauses the sandbox.
	ProcessExitActionPause ProcessExitActionKind = "pause"
	// ProcessExitActionKindUnknown represents a newer API value.
	ProcessExitActionKindUnknown ProcessExitActionKind = "unknown"
)

// ProcessExitActionStatus describes whether the action is unset, armed or fired.
type ProcessExitActionStatus string

const (
	// ProcessExitActionUnset means no action is armed.
	ProcessExitActionUnset ProcessExitActionStatus = "unset"
	// ProcessExitActionArmed means the sandbox is watching the process.
	ProcessExitActionArmed ProcessExitActionStatus = "armed"
	// ProcessExitActionFired means the process exited and the delay elapsed.
	ProcessExitActionFired ProcessExitActionStatus = "fired"
	// ProcessExitActionStatusUnknown represents a newer API value.
	ProcessExitActionStatusUnknown ProcessExitActionStatus = "unknown"
)

// CreateProcessExitActionOptions names a running process and the action to arm.
type CreateProcessExitActionOptions struct {
	PID    int
	Action ProcessExitActionKind
	// Delay is optional, in whole seconds from 0 through 24 hours.
	Delay time.Duration
}

// ProcessExitAction is the sandbox's process exit action. When Status is
// ProcessExitActionUnset, the other action fields are absent or zero.
type ProcessExitAction struct {
	// ID is the value to send as IfMatch to cancel an armed action.
	ID           string
	PID          *int
	Action       ProcessExitActionKind
	DelaySeconds *int64
	Status       ProcessExitActionStatus
	// CreatedAt is zero if absent, including for an action restored from another sandbox's memory.
	CreatedAt time.Time
	RawAction string
	RawStatus string
}

// CreateProcessExitAction arms a lifecycle action for when a running process
// in the sandbox exits.
func (s *Sandbox) CreateProcessExitAction(
	ctx context.Context, opts *CreateProcessExitActionOptions,
) (*ProcessExitAction, error) {
	if opts == nil {
		return nil, badRequest("CreateProcessExitActionOptions is required")
	}
	pid := opts.PID
	if pid < math.MinInt32 || pid > math.MaxInt32 {
		return nil, badRequest("PID must be a signed 32-bit integer")
	}
	kind := api.ProcessExitActionKind(opts.Action)
	if !kind.Valid() {
		return nil, badRequest("Action must be delete, stop or pause")
	}
	if opts.Delay < 0 || opts.Delay > 24*time.Hour || opts.Delay%time.Second != 0 {
		return nil, badRequest("Delay must be a whole number of seconds between 0 and 86400")
	}
	body := api.CreateSandboxProcessExitActionRequest{Pid: int32(pid), Action: kind}
	if opts.Delay != 0 {
		delay := wireSeconds(opts.Delay)
		body.DelaySeconds = &delay
	}
	var raw JSONValue
	err := s.processExitActionRequest(ctx, apiRequest{Method: http.MethodPost, Body: body, Result: &raw})
	if err != nil {
		return nil, err
	}
	return parseProcessExitAction(raw)
}

// GetProcessExitAction returns the process exit action, or an unset status
// when there is none.
func (s *Sandbox) GetProcessExitAction(ctx context.Context) (*ProcessExitAction, error) {
	var raw JSONValue
	if err := s.processExitActionRequest(ctx, apiRequest{Method: http.MethodGet, Result: &raw}); err != nil {
		return nil, err
	}
	return parseProcessExitAction(raw)
}

// CancelProcessExitAction cancels an action that has not fired. Pass the
// action's ID as IfMatch. A stale ID returns ErrStaleProcessExitAction.
func (s *Sandbox) CancelProcessExitAction(ctx context.Context, opts *IfMatchOptions) error {
	if err := sandboxIfMatch(opts); err != nil {
		return err
	}
	return s.processExitActionRequest(ctx, apiRequest{
		Method: http.MethodDelete, Headers: http.Header{"If-Match": {opts.IfMatch}},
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

func parseProcessExitAction(raw JSONValue) (*ProcessExitAction, error) {
	object, err := parseObject(raw, "process exit action")
	if err != nil {
		return nil, err
	}
	var result ProcessExitAction
	if result.RawStatus, err = field[string](object, "status", true); err != nil {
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
	if result.PID, err = processInt32(object, "pid"); err != nil {
		return nil, err
	}
	if result.DelaySeconds, err = sandboxOptionalInteger(object, "delay_seconds"); err != nil {
		return nil, err
	}
	if result.DelaySeconds != nil && *result.DelaySeconds < 0 {
		return nil, badRequest("response field delay_seconds must be non-negative")
	}
	if result.CreatedAt, err = timestampField(object, "created_at"); err != nil {
		return nil, err
	}
	return &result, nil
}
