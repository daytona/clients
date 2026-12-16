// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daytona/clients/cli/internal/mcp/creds"
)

var ErrResultLifecycle = errors.New("sandbox result release lifecycle is not configured")

func RegisterSandbox(s *mcp.Server, r *Runtime) error {
	if r.HoldResult == nil {
		return ErrResultLifecycle
	}
	return sandboxtools.Register(s, r.callSandbox, r.Sandbox == "")
}

func (r *Runtime) callSandbox(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	responseContext := ctx
	if len(req.Params.Arguments) > 4<<20 {
		return ErrorResult(invalid("arguments exceed 4 MiB")), nil
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil || args == nil {
		return ErrorResult(invalid("arguments must be a JSON object")), nil
	}
	id := r.Sandbox
	if id == "" {
		if err := json.Unmarshal(args["sandbox"], &id); err != nil || strings.TrimSpace(id) == "" || id == "." || id == ".." {
			return ErrorResult(invalid("sandbox must be a sandbox ID")), nil
		}
		delete(args, "sandbox")
	} else if _, supplied := args["sandbox"]; supplied {
		return ErrorResult(invalid("sandbox is fixed for this connection")), nil
	}
	var arguments bytes.Buffer
	encoder := json.NewEncoder(&arguments)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(args); err != nil {
		return ErrorResult(err), nil
	}
	raw := json.RawMessage(arguments.Bytes())
	ctx, cancel := context.WithTimeout(ctx, sandboxtools.CallDeadline(req.Params.Name, raw, req.Params.GetProgressToken() != nil))
	defer cancel()
	progress := sandboxtools.ProgressFor(req, nil)
	if progress != nil {
		notify := progress
		var mu sync.Mutex
		count := 0.0
		progress = func(ctx context.Context, _ float64, message string) {
			mu.Lock()
			defer mu.Unlock()
			count++
			notify(ctx, count, message)
		}
	}
	access, err := withProgress(ctx, progress, func(ctx context.Context) (creds.SandboxAccess, error) {
		return r.Credentials.Sandbox(ctx, id)
	})
	if err != nil {
		return r.modeError(err), nil
	}
	result, err := r.runSandbox(ctx, req, sandboxCall{access: access, args: raw, id: id, progress: progress})
	if err != nil {
		return r.modeError(err), nil
	}
	if result.Code == "BINARY_FILE" {
		if access.Detail.Class == "windows" {
			note(result.Tool, "Binary transfer is not available through MCP on Windows; use the SDK's or CLI's file transfer.")
		} else {
			note(result.Tool, "Download it with sandbox_download_url.")
		}
	}
	size, err := sandboxtools.ResultCharacters(result.Tool)
	if err != nil || size > 40000 {
		result.Release()
		return ErrorResult(&ToolError{Code: "RESULT_TOO_LARGE", Message: "sandbox result exceeds the response budget"}), nil
	}
	r.HoldResult(responseContext, req, result)
	return result.Tool, nil
}

type sandboxCall struct {
	access   creds.SandboxAccess
	args     json.RawMessage
	id       string
	progress sandboxtools.ProgressFunc
}

func (r *Runtime) runSandbox(ctx context.Context, req *mcp.CallToolRequest, call sandboxCall) (sandboxtools.Result, error) {
	refreshedToken, refreshedURL, handledState := false, false, false
	actionNote := ""
	for {
		daemon, err := r.Pool.Daemon(call.access)
		if err != nil {
			return sandboxtools.Result{}, err
		}
		// Waits end before the sandbox token expires, so a long wait hands
		// its process over instead of meeting the expired-token refusal.
		// The shared State keys its entries by the sandbox the platform
		// resolved for this caller and its route, never by the caller's text.
		env := sandboxtools.Env{SandboxID: call.access.Detail.Id, Route: value(call.access.Detail.ToolboxProxyUrl),
			Daemon: daemon, OS: sandboxOS(call.access.Detail.Class),
			Grant: sandboxtools.Grant{Exec: true, FS: true}, Hold: sandboxtools.HoldUnknown,
			CredentialExpiry: call.access.ExpiresAt}
		result := sandboxtools.Run(ctx, r.State, env, req.Params.Name, call.args, call.progress)
		if result.Outcome != nil {
			outcome := *result.Outcome
			// Delivered reports a write that may have reached the sandbox; a
			// failed read alone changed nothing.
			if mutatingTool(req.Params.Name) && result.Delivered {
				check := "Check sandbox_process_list"
				if req.Params.Name == "sandbox_write_file" || req.Params.Name == "sandbox_edit_file" {
					check = "Re-read the file with sandbox_read_file"
				}
				outcome.Message = "The request may have reached the sandbox. " + check + " before calling again."
				outcome.Delivery = sandboxtools.DeliveryUnknown
			}
			result.Tool = r.modeError(&outcome)
		}
		if result.Outcome == nil || result.Delivered || result.Outcome.Delivery != sandboxtools.NotDelivered {
			if actionNote != "" {
				note(result.Tool, actionNote)
			}
			return result, nil
		}
		outcome := result.Outcome
		switch {
		case !handledState && (outcome.Code == "SANDBOX_NOT_RUNNING" || outcome.Code == "SANDBOX_WAKING"):
			handledState = true
			action, err := r.recoverState(ctx, req.Params.Name, call)
			if err != nil {
				result.Release()
				return sandboxtools.Result{}, err
			}
			if action == "" {
				return result, nil
			}
			actionNote = action
		case outcome.Status == http.StatusUnauthorized && !refreshedToken:
			refreshedToken = true
			r.Credentials.InvalidateSandbox(call.id, call.access.Token)
		case !refreshedURL && (outcome.Status == 401 || outcome.Status == 404 || outcome.Code == "CONNECTION_FAILED"):
			refreshedURL = true
			changed, err := r.refreshRoute(ctx, call.id, call.access)
			if err != nil {
				result.Release()
				return sandboxtools.Result{}, err
			}
			if !changed {
				if outcome.Status == 401 {
					result.Release()
					return sandboxtools.Result{}, proxyTokenError()
				}
				return result, nil
			}
		default:
			return result, nil
		}
		result.Release()
		call.access, err = withProgress(ctx, call.progress, func(ctx context.Context) (creds.SandboxAccess, error) {
			return r.Credentials.Sandbox(ctx, call.id)
		})
		if err != nil {
			return sandboxtools.Result{}, err
		}
	}
}

func proxyTokenError() error {
	return &ToolError{Code: "UNAUTHORIZED", Message: "this region's proxy did not accept a sandbox token; ask the region's administrator to update its proxy"}
}

func (r *Runtime) modeError(err error) *mcp.CallToolResult {
	result := ErrorResult(err)
	if r.Sandbox != "" {
		return OneSandboxResult(result)
	}
	return result
}

func stateError(id, status, detail string) error {
	return &ToolError{Code: "SANDBOX_NOT_RUNNING", Message: fmt.Sprintf("sandbox %s is %s; %s", id, status, detail)}
}
