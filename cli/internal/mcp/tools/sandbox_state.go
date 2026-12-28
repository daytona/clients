// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/macguard"
	"github.com/daytona/clients/cli/internal/workload"
)

func mutatingTool(name string) bool {
	switch name {
	case "sandbox_exec", "sandbox_process_kill", "sandbox_write_file", "sandbox_edit_file":
		return true
	default:
		return false
	}
}

func (r *Runtime) recoverState(ctx context.Context, tool string, call sandboxCall) (string, error) {
	return withProgress(ctx, call.progress, func(ctx context.Context) (string, error) {
		id := call.id
		resolved, err := r.Resolve(ctx, id)
		if err != nil {
			return "", err
		}
		status := resolved.Detail.Status
		// A restart's stop reads stopping with its start pending: that start
		// is waited for, never requested again, even if the queue gives up
		// on it while the stop finishes.
		var transitionWake *workload.Wake
		if status == "stopping" && resolved.Detail.StartPending != nil && *resolved.Detail.StartPending {
			transitionWake = &workload.Wake{Operation: "start"}
			if resolved.Detail.Version != nil {
				transitionWake.Fence = *resolved.Detail.Version
			}
		}
		if status == "pausing" || status == "stopping" {
			waitCtx, cancel := workContext(ctx)
			defer cancel()
			target := "paused"
			if status == "stopping" {
				target = "stopped"
			}
			for resolved.Detail.Status == status {
				query := url.Values{"wait_exact": {target}, "timeout_ms": {waitMillis(waitCtx)}}
				if err := resolved.Client.Do(waitCtx, http.MethodGet, sandboxPath(id), query, nil, &resolved.Detail); err != nil {
					return "", err
				}
				if resolved.Detail.Status == status {
					if err := waitPoll(waitCtx); err != nil {
						return "", stateError(id, status, "call the tool again")
					}
				}
			}
			r.forgetSandbox(id, resolved.Detail.Id)
			status = resolved.Detail.Status
		}
		action := ""
		// A start, resume or restart already waiting in the queue is waited
		// for, never requested again; reads from before this one are
		// ignored. Without a version the wake has no fence (0): every read
		// is at or after it.
		var wake *workload.Wake
		pending := resolved.Detail.StartPending != nil && *resolved.Detail.StartPending
		if pending && status != "running" {
			wake = &workload.Wake{Operation: "start"}
			if resolved.Detail.Version != nil {
				wake.Fence = *resolved.Detail.Version
			}
			if status == "paused" || status == "resuming" {
				wake.Operation = "resume"
			}
			if status == "paused" || status == "stopped" {
				status = "waking"
			}
		} else if transitionWake != nil && status == "stopped" {
			wake, status = transitionWake, "waking"
		}
		switch status {
		case "running":
			return "", nil
		case "paused", "stopped":
			action = "resume"
			if status == "stopped" {
				action = "start"
			}
			if !mutatingTool(tool) {
				return "", stateError(id, status, "call sandbox_exec to "+action+" it")
			}
			if action == "start" && resolved.Detail.Class == "macos" {
				if err := CheckMacStart(ctx, resolved.Client, resolved.Detail); err != nil {
					return "", err
				}
			}
			accepted, err := postWake(ctx, resolved.Client, sandboxPath(id)+"/"+action)
			if err != nil {
				return "", err
			}
			wake = workload.ParseWake(action, accepted)
			r.forgetSandbox(id, resolved.Detail.Id)
		case "queued", "pending", "assigned", "booting", "starting", "creating", "resuming", "waking":
			action = "wait for"
		default:
			return "", stateError(id, status, value(resolved.Detail.Error))
		}
		waitCtx, cancel := workContext(ctx)
		defer cancel()
		detail := resolved.Detail
		// Each read is decoded afresh, and a read older than the fence never
		// ends the wait, even when it says running.
		pendingReads := 0
		for {
			query := url.Values{"wait": {"running"}, "timeout_ms": {waitMillis(waitCtx)}}
			if wake != nil && wake.Operation == "resume" {
				query = resumeQuery(waitCtx)
			}
			// While a start or resume waits in the queue, reads come every
			// second or two: a long hold would end only when the wake does.
			cadence := pollInterval
			if workload.WakePending(detail, wake) {
				cadence = workload.PendingPollIntervals[min(pendingReads, len(workload.PendingPollIntervals)-1)]
				pendingReads++
				if query != nil {
					held, _ := strconv.ParseInt(query.Get("timeout_ms"), 10, 64)
					query.Set("timeout_ms", strconv.FormatInt(min(held, cadence.Milliseconds()), 10))
				}
			}
			readStarted := time.Now()
			var read gen.Sandbox
			err := resolved.Client.Do(waitCtx, http.MethodGet, sandboxPath(id), query, nil, &read)
			if err != nil {
				if waitCtx.Err() != nil {
					return "", stillWaking(id, detail, wake)
				}
				return "", err
			}
			detail = read
			delay := wakeDelay(waitCtx, max(pollInterval, cadence-time.Since(readStarted)), wake, query != nil)
			if wake != nil && detail.Version != nil && *detail.Version < wake.Fence {
				if err := waitPollFor(waitCtx, delay); err != nil {
					return "", stillWaking(id, detail, wake)
				}
				continue
			}
			if err := wakeSettled(id, detail, wake); err != nil {
				return "", err
			}
			switch detail.Status {
			case "running":
				r.forgetSandbox(id, resolved.Detail.Id)
				switch action {
				case "resume":
					return "The sandbox was resumed before this call.", nil
				case "start":
					return "The sandbox was started before this call.", nil
				default:
					return "The sandbox became running before this call.", nil
				}
			case "failed", "lost", "deleted", "deleting":
				return "", stateError(id, detail.Status, value(detail.Error))
			}
			if err := waitPollFor(waitCtx, delay); err != nil {
				return "", stillWaking(id, detail, wake)
			}
		}
	})
}

// wakeDelay is the pause before a wake's next read: for a fenced resume it
// keeps the last second before ctx's deadline for the unheld read
// (workload.ResumePause); held says whether the last read was held.
func wakeDelay(ctx context.Context, delay time.Duration, wake *workload.Wake, held bool) time.Duration {
	if deadline, ok := ctx.Deadline(); ok && wake != nil && wake.Operation == "resume" {
		return workload.ResumePause(delay, time.Until(deadline), held)
	}
	return delay
}

// resumeQuery is the read of a fenced resume. The server does not release a
// wait for running when a resume settles back to paused, so holds stay short
// and the last read before the deadline is not held at all.
func resumeQuery(ctx context.Context) url.Values {
	hold := 5 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		hold = min(hold, time.Until(deadline)-time.Second)
	}
	if hold <= 0 {
		return nil
	}
	return url.Values{"wait": {"running"}, "timeout_ms": {strconv.FormatInt(hold.Milliseconds(), 10)}}
}

// postWake sends a start or resume and returns its 202 body; an empty or
// unreadable body is no error, because the server has accepted the request.
func postWake(ctx context.Context, c *api.Client, path string) ([]byte, error) {
	resp, err := c.Stream(ctx, http.MethodPost, path, nil, nil, "application/json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return body, nil
}

// wakeSettled reports a start or resume that ended without reaching running.
// start_pending is the authority, and only on a read at or after the fence;
// without a fence (an older server) the wait keeps today's rules.
func wakeSettled(id string, detail gen.Sandbox, wake *workload.Wake) error {
	if wake == nil || !atFence(detail, wake) || detail.StartPending == nil || *detail.StartPending {
		return nil
	}
	if detail.Status != "stopped" && detail.Status != "paused" {
		return nil
	}
	if detail.LastError != nil && *detail.LastError == gen.QUEUETIMEOUT {
		kept := "its data"
		if wake.Operation == "resume" {
			kept = "its memory and data"
		}
		return &ToolError{Code: "SANDBOX_NOT_RUNNING", Message: fmt.Sprintf("%s of sandbox %s timed out in the queue; the sandbox is %s with %s; call the tool again later to %s it", wake.Operation, id, detail.Status, kept, wake.Operation)}
	}
	reason := "call the tool again"
	if detail.LastError != nil && *detail.LastError != "" {
		reason = string(*detail.LastError) + "; call the tool again"
	}
	return stateError(id, detail.Status, reason)
}

// stillWaking reports a wait that ran out. With a fence, only a read at or
// after it can say the wake is no longer pending; an older snapshot (the one
// taken before the start was sent) cannot.
func stillWaking(id string, detail gen.Sandbox, wake *workload.Wake) error {
	if wake == nil {
		return stateError(id, detail.Status, "call the tool again")
	}
	if atFence(detail, wake) && (detail.StartPending == nil || !*detail.StartPending) {
		return stateError(id, detail.Status, "call the tool again")
	}
	return &ToolError{Code: "SANDBOX_NOT_RUNNING", Message: fmt.Sprintf("sandbox %s is still waiting to %s; it will %s when capacity frees up; call the tool again", id, wake.Operation, wake.Operation)}
}

// atFence reports whether a read is at or after the wake's fence: one with
// a version at least the fence's, or, for a wake found pending without a
// version (no fence), any read.
func atFence(detail gen.Sandbox, wake *workload.Wake) bool {
	if detail.Version == nil {
		return wake.Fence == 0
	}
	return *detail.Version >= wake.Fence
}

// CheckMacStart refuses a start that could purchase a reservation. Pagination
// is bounded by cursor-cycle detection and the enclosing call's deadline.
func CheckMacStart(ctx context.Context, c *api.Client, detail gen.Sandbox) error {
	found, err := macguard.Available(ctx, detail.RegionId, func(ctx context.Context, cursor string) (macguard.Page, error) {
		var page gen.ReservationPage
		query := url.Values{"limit": {"100"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		if err := c.Do(ctx, http.MethodGet, "/reservations", query, nil, &page); err != nil {
			return macguard.Page{}, err
		}
		out := macguard.Page{NextCursor: value(page.NextCursor)}
		for _, reservation := range page.Reservations {
			out.Reservations = append(out.Reservations, macguard.Reservation{Region: reservation.RegionId, Status: string(reservation.Status)})
		}
		return out, nil
	})
	if err != nil || !found {
		return macPurchaseError()
	}
	return nil
}

func macPurchaseError() error {
	return &ToolError{Code: "FORBIDDEN", Message: "this would buy a Mac reservation billed to the organization; buy one from the dashboard or with `daytona reservation create`, then call again"}
}
