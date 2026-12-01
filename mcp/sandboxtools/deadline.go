// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const callReserve = 5 * time.Second

// CallDeadline returns the total call budget. Only a process wait with a
// progress token can extend the default 45 seconds.
func CallDeadline(tool string, args json.RawMessage, hasProgressToken bool) time.Duration {
	if !hasProgressToken {
		return 45 * time.Second
	}
	switch tool {
	case "sandbox_exec", "sandbox_process_logs":
		var input struct {
			WaitSeconds int  `json:"wait_seconds"`
			Background  bool `json:"background"`
		}
		if err := json.Unmarshal(args, &input); err != nil || input.Background {
			return 45 * time.Second
		}
		return max(45*time.Second, time.Duration(min(max(input.WaitSeconds, 0), 600)+15)*time.Second)
	default:
		return 45 * time.Second
	}
}

func waitBudget(ctx context.Context, requested time.Duration) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		return max(0, min(requested, time.Until(deadline)-callReserve))
	}
	return requested
}

func waitMilliseconds(ctx context.Context, requested time.Duration) int64 {
	return max(1, waitBudget(ctx, requested).Milliseconds())
}

// ProgressFor binds notifications to the originating request and context.
// Notification failures are reported to onError; nil disables error reporting.
func ProgressFor(req *mcp.CallToolRequest, onError func(error)) ProgressFunc {
	token := req.Params.GetProgressToken()
	if token == nil {
		return nil
	}
	return func(ctx context.Context, progress float64, message string) {
		if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: token, Progress: progress, Message: message,
		}); err != nil && onError != nil {
			onError(err)
		}
	}
}

// startProgress is paired with its returned join function by each waiting
// handler. It never outlives the call and does not send after the handler ends.
func startProgress(ctx context.Context, progress ProgressFunc) func() {
	if progress == nil {
		return func() {}
	}
	waitCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		elapsed := 0.0
		for {
			select {
			case <-waitCtx.Done():
				return
			case <-ticker.C:
				elapsed += 10
				progress(waitCtx, elapsed, "Waiting for the process")
			}
		}
	})
	return func() { cancel(); wg.Wait() }
}
