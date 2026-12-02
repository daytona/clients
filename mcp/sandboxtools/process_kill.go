// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func init() { handlers["sandbox_process_kill"] = killProcess }

type killInput struct {
	ProcessID string `json:"process_id"`
	Force     bool   `json:"force"`
}

type processSignal struct {
	Signal          string `json:"signal"`
	EscalateTo      string `json:"escalateTo,omitempty"`
	EscalateAfterMS int    `json:"escalateAfterMs,omitempty"`
}

type killOutput struct {
	ProcessID string `json:"process_id"`
	Status    string `json:"status"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Note      string `json:"note,omitempty"`
}

func killProcess(ctx context.Context, c *call, raw json.RawMessage) (result Result) {
	defer func() { result = c.processResult(ctx, result) }()
	var input killInput
	if err := decodeArgs(raw, &input); err != nil {
		return c.failure(err)
	}
	record, err := c.getProcess(ctx, input.ProcessID)
	if err != nil {
		return c.failure(err)
	}
	if record.State == "terminal" {
		return killedProcess(record)
	}
	signal := processSignal{Signal: "SIGTERM", EscalateTo: "SIGKILL", EscalateAfterMS: 10000}
	switch record.Kind {
	case "code":
		signal = processSignal{Signal: "SIGINT"}
	case "exec", "pty", "session":
		if input.Force {
			signal = processSignal{Signal: "SIGKILL"}
		}
	default:
		return toolError("INVALID_RESPONSE", "process kind does not support signaling")
	}
	observed, err := c.signalAndObserve(ctx, record, signal)
	if err != nil {
		var guest *daemonError
		if record.Kind == "code" && errors.As(err, &guest) &&
			guest.Status == http.StatusBadRequest && guest.Code == "UNSUPPORTED_OPERATION" {
			switch {
			case strings.Contains(guest.Message, "has not reached a kernel session yet"):
				return guestError(guest.Code, "the code execution is still starting; call the tool again")
			case strings.Contains(guest.Message, "only the active code member can be interrupted"):
				return guestError(guest.Code, "queued behind the running cell; interrupt that cell or delete session "+
					clipError(record.SessionID, 128))
			}
		}
		return c.failure(err)
	}
	return killedProcess(observed)
}

func (c *call) signalAndObserve(
	ctx context.Context, record processRecord, signal processSignal,
) (processRecord, error) {
	current := record
	// Polling belongs to the wait budget; the original context retains the reserve
	// for the final record read and response after a successful signal.
	pollCtx, cancel := context.WithTimeout(ctx, waitBudget(ctx, 40*time.Second))
	defer cancel()
	for {
		err := c.sendProcessSignal(ctx, current.ID, signal)
		if err == nil {
			if _, waitErr := c.waitProcess(ctx, current.ID, 30*time.Second, nil); waitErr != nil {
				return processRecord{}, waitErr
			}
			return c.getProcess(ctx, current.ID)
		}
		var guest *daemonError
		if !errors.As(err, &guest) || guest.Status != http.StatusConflict || guest.Code != "PROCESS_TERMINAL" {
			return processRecord{}, err
		}
		current, err = c.getProcess(ctx, current.ID)
		if err != nil {
			return processRecord{}, err
		}
		if current.State == "terminal" {
			return current, nil
		}
		current, err = c.pollSignalTarget(pollCtx, current.ID)
		if err != nil {
			return processRecord{}, err
		}
		if current.State == "terminal" {
			return current, nil
		}
	}
}

func (c *call) sendProcessSignal(ctx context.Context, id string, signal processSignal) error {
	body, err := json.Marshal(signal)
	if err != nil {
		return fmt.Errorf("encode process signal: %w", err)
	}
	resp, err := c.do(ctx, requestSpec{
		Method: http.MethodPost, Path: "/processes/" + id + "/signals",
		Body: bytes.NewReader(body), ContentType: "application/json",
	})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (c *call) pollSignalTarget(ctx context.Context, id string) (processRecord, error) {
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return processRecord{}, ctx.Err()
			}
			return processRecord{}, &localError{"REQUEST_TIMEOUT", "the process is still starting; call the tool again"}
		case <-timer.C:
			record, err := c.getProcess(ctx, id)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return processRecord{}, &localError{
						"REQUEST_TIMEOUT", "the process is still starting; call the tool again",
					}
				}
				return processRecord{}, err
			}
			if record.State == "terminal" || record.PID != nil {
				return record, nil
			}
			timer.Reset(200 * time.Millisecond)
		}
	}
}

func killedProcess(record processRecord) Result {
	result := killOutput{
		ProcessID: record.ID, Status: processStatus(record), ExitCode: record.ExitCode, SessionID: record.SessionID,
	}
	switch {
	case record.Kind == "code" && record.State != "terminal":
		result.Note = "A code execution stops only by an interrupt or by deleting its kernel session " +
			record.SessionID + "."
	case record.SessionID != "":
		result.Note = "This is the target's observed status; other work in session " +
			record.SessionID + " may still be running."
	}
	return structuredResult(result)
}
