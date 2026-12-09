// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daytona/clients/cli/internal/mcp/tools"
)

type callIdentity struct {
	key                  [32]byte
	user, client, caller string
	sandbox, userAgent   string
	received             time.Time
}

type callObserver struct {
	mu      sync.Mutex
	active  map[[32]byte]int
	metrics *Metrics
	logger  *slog.Logger
	now     func() time.Time
}

func (o *callObserver) acquire(key [32]byte) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.active[key] >= 32 {
		return false
	}
	o.active[key]++
	return true
}

func (o *callObserver) release(key [32]byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.active[key]--
	if o.active[key] == 0 {
		delete(o.active, key)
	}
}

func (o *callObserver) middleware(identity callIdentity) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			call, ok := request.(*mcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil {
				return next(ctx, method, request)
			}
			start := o.now()
			if !identity.received.IsZero() {
				start = identity.received
			}
			deadline := start.Add(sandboxtools.CallDeadline(call.Params.Name, call.Params.Arguments, call.Params.GetProgressToken() != nil))
			ctx, cancel := context.WithDeadline(ctx, deadline)
			defer cancel()
			ctx, traces := withTraces(ctx)
			client := identity.userAgent
			if info := call.ClientInfo(); info != nil {
				client = info.Name
			}
			labels := callLabels{tool: toolLabel(call.Params.Name), client: clientLabel(client)}
			var result mcp.Result
			var err error
			if o.acquire(identity.key) {
				defer o.release(identity.key)
				result, err = next(ctx, method, request)
			} else {
				result = tools.ErrorResult(&tools.ToolError{Code: "RATE_LIMITED", Message: "too many tool calls in flight; wait and retry"})
			}
			outcome, code := callOutcome(result, err)
			labels.outcome = outcome
			duration := o.now().Sub(start)
			o.metrics.call(labels, duration)
			sandbox := identity.sandbox
			if sandbox == "" {
				var args struct {
					Sandbox    string `json:"sandbox"`
					PathParams struct {
						SandboxID string `json:"sandbox_id"`
					} `json:"path_params"`
				}
				if json.Unmarshal(call.Params.Arguments, &args) == nil {
					sandbox = args.Sandbox
					if sandbox == "" {
						sandbox = args.PathParams.SandboxID
					}
				}
			}
			level := slog.LevelInfo
			if labels.outcome != "success" {
				level = slog.LevelWarn
			}
			o.logger.LogAttrs(ctx, level, "mcp tool call",
				slog.String("tool", labels.tool), slog.String("sandbox_id", logID(sandbox)),
				slog.String("outcome", labels.outcome), slog.String("error_code", code),
				slog.Duration("duration", duration), slog.Any("trace_ids", traces.snapshot()),
				slog.String("caller", identity.caller), slog.String("user", identity.user),
				slog.String("client_id", identity.client))
			return result, err
		}
	}
}

func callOutcome(result mcp.Result, err error) (string, string) {
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "error", "REQUEST_TIMEOUT"
		}
		if errors.Is(err, context.Canceled) {
			return "cancelled", "REQUEST_CANCELLED"
		}
		var rpc *jsonrpc.Error
		if errors.As(err, &rpc) {
			return "error", fmt.Sprint(rpc.Code)
		}
		return "error", "INTERNAL_ERROR"
	}
	if call, ok := result.(*mcp.CallToolResult); ok && call == nil {
		return "error", "INTERNAL_ERROR"
	}
	if call, ok := result.(*mcp.CallToolResult); ok && call.IsError {
		// A failure without a well-formed code (none, too long, or not an
		// identifier) is logged and counted under one bounded fallback.
		code, _ := call.Meta["com.daytona/error_code"].(string)
		if code == "" || len(code) > 128 {
			return "error", "UNKNOWN"
		}
		for _, r := range code {
			if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
				return "error", "UNKNOWN"
			}
		}
		return "error", code
	}
	return "success", ""
}

func logID(value string) string {
	if len(value) > 128 {
		return "unknown"
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return "unknown"
		}
	}
	return value
}

func toolLabel(name string) string {
	switch name {
	case "sandbox_create", "sandbox_list", "sandbox_delete", "sandbox_exec",
		"sandbox_process_list", "sandbox_process_logs", "sandbox_process_kill",
		"sandbox_read_file", "sandbox_write_file", "sandbox_edit_file", "sandbox_list_files",
		"sandbox_preview_url", "sandbox_upload_url", "sandbox_download_url",
		"daytona_api_search", "daytona_api_read", "daytona_api_write":
		return name
	default:
		return "other"
	}
}

func clientLabel(name string) string {
	base, _, _ := strings.Cut(strings.ToLower(name), "/")
	switch base {
	case "claude-code", "claude code":
		return "claude_code"
	case "claude.ai", "claude":
		return "claude_ai"
	case "chatgpt":
		return "chatgpt"
	case "cursor":
		return "cursor"
	case "vscode", "visual studio code", "vs code":
		return "vscode"
	case "codex", "codex-mcp-client":
		return "codex"
	default:
		return "other"
	}
}
