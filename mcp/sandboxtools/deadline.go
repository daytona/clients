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
		// A float64, as the schema check reads it, so 30.0 counts as 30.
		var input struct {
			WaitSeconds float64 `json:"wait_seconds"`
			Background  bool    `json:"background"`
		}
		if err := json.Unmarshal(args, &input); err != nil || input.Background {
			return 45 * time.Second
		}
		return max(45*time.Second, time.Duration(min(max(input.WaitSeconds, 0), 600)+15)*time.Second)
	default:
		return 45 * time.Second
	}
}

// credentialExpiryKey carries Env.CredentialExpiry in a call's context, so
// every wait, wherever it is computed, ends before it.
type credentialExpiryKey struct{}

func waitBudget(ctx context.Context, requested time.Duration) time.Duration {
	deadline, ok := ctx.Deadline()
	if expiry, set := ctx.Value(credentialExpiryKey{}).(time.Time); set && (!ok || expiry.Before(deadline)) {
		deadline, ok = expiry, true
	}
	if ok {
		return max(0, min(requested, time.Until(deadline)-callReserve))
	}
	return requested
}

func waitMilliseconds(ctx context.Context, requested time.Duration) int64 {
	return max(1, waitBudget(ctx, requested).Milliseconds())
}

// waitRound is the longest a daemon request holds while it waits for a
// process: a create's wait and each /wait round. A longer wait goes on in
// rounds, so no request stays open, and quiet, for minutes, which proxies and
// load balancers in front of a toolbox may cut.
const waitRound = 30 * time.Second

// processWait is one wait for a process that may span requests: a create's
// hold, then /wait rounds. It counts from when its first request is sent, and
// stays within the call's deadline.
type processWait struct {
	requested time.Duration
	started   time.Time     // when the first request was sent
	sentAt    time.Time     // when the last request was sent
	hold      time.Duration // the last request's hold, as sent
	first     bool          // the request being built is the wait's first
}

// holdMilliseconds is the hold of the next request, as of now: sent is false
// when the request is built, true when it is sent (DoOptions.QueryAtSend). A
// Daemon that sends the query as built leaves the times of building.
func (w *processWait) holdMilliseconds(ctx context.Context, sent bool) int64 {
	now := time.Now()
	if !sent {
		w.first = w.started.IsZero()
	}
	if w.first {
		w.started = now
	}
	w.sentAt = now
	ms := max(1, min(waitRound, waitBudget(ctx, w.requested-now.Sub(w.started))).Milliseconds())
	w.hold = time.Duration(ms) * time.Millisecond
	return ms
}

// remaining is the wait left, within the call's deadline.
func (w *processWait) remaining(ctx context.Context) time.Duration {
	if w.started.IsZero() {
		return waitBudget(ctx, w.requested)
	}
	return waitBudget(ctx, w.requested-time.Since(w.started))
}

// answeredEarly reports whether the last request was answered before its hold
// ended, which a daemon does only when the process has ended.
func (w *processWait) answeredEarly() bool { return time.Since(w.sentAt) < w.hold }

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
