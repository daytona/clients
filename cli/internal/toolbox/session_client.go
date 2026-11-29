// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"net/url"
	"strings"
	"time"

	tbgen "github.com/daytona/clients/cli/gen/toolbox"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
)

// StartProcess creates a process without waiting for it (POST /processes):
// a shell session (kind=session) or a command queued in one. The result
// keeps the toolbox's JSON.
//
// As in createStreamProcess, the create is detached from cancellation (not
// from the caller's deadline, and bounded at 30s): when the caller is
// interrupted while the request is in flight, the process the toolbox
// created is returned together with the interruption, so the caller can
// report its id instead of leaving it untracked.
func (c *Client) StartProcess(ctx context.Context, body tbgen.CreateProcessRequest) (api.Raw[tbgen.ProcessDto], error) {
	if err := cerr.FromContext(ctx); err != nil {
		return api.Raw[tbgen.ProcessDto]{}, err
	}
	deadline := time.Now().Add(30 * time.Second)
	if callerDeadline, ok := ctx.Deadline(); ok && callerDeadline.Before(deadline) {
		deadline = callerDeadline
	}
	createCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	var out api.Raw[tbgen.ProcessDto]
	if err := c.PostJSON(createCtx, "/processes", nil, body, &out); err != nil {
		if contextErr := cerr.FromContext(createCtx); contextErr != nil {
			return api.Raw[tbgen.ProcessDto]{}, contextErr
		}
		return api.Raw[tbgen.ProcessDto]{}, err
	}
	if strings.TrimSpace(out.V.Id) == "" {
		// Without an id nothing can follow, wait for or delete the process.
		return api.Raw[tbgen.ProcessDto]{}, cerr.New(cerr.ExitFailure, "POST /processes: the toolbox answered without a process id")
	}
	out.V = normalizeProcess(out.V)
	return out, cerr.FromContext(ctx)
}

// DeleteProcess deletes a process record and its logs (DELETE
// /processes/{id}). For a shell session it also ends the shell and removes
// every command that ran in it.
func (c *Client) DeleteProcess(ctx context.Context, id string) error {
	return c.Delete(ctx, "/processes/"+url.PathEscape(id))
}
