// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"net/http"
	"net/url"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/macguard"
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
			if err := resolved.Client.Do(ctx, http.MethodPost, sandboxPath(id)+"/"+action, nil, nil, nil); err != nil {
				return "", err
			}
			r.forgetSandbox(id, resolved.Detail.Id)
		case "queued", "pending", "assigned", "booting", "starting", "creating", "resuming", "waking":
			action = "wait for"
		default:
			return "", stateError(id, status, value(resolved.Detail.Error))
		}
		waitCtx, cancel := workContext(ctx)
		defer cancel()
		detail := resolved.Detail
		for detail.Status != "running" {
			query := url.Values{"wait": {"running"}, "timeout_ms": {waitMillis(waitCtx)}}
			err := resolved.Client.Do(waitCtx, http.MethodGet, sandboxPath(id), query, nil, &detail)
			if err != nil {
				if waitCtx.Err() != nil {
					return "", stateError(id, detail.Status, "call the tool again")
				}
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
			if err := waitPoll(waitCtx); err != nil {
				return "", stateError(id, detail.Status, "call the tool again")
			}
		}
		return "The sandbox is running.", nil
	})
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
