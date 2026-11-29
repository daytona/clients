// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"net/url"

	tbgen "github.com/daytona/clients/cli/gen/toolbox"
	"github.com/daytona/clients/cli/internal/api"
)

// StartProcess creates a process without waiting for it (POST /processes):
// a shell session (kind=session) or a command queued in one. The result
// keeps the toolbox's JSON.
func (c *Client) StartProcess(ctx context.Context, body tbgen.CreateProcessRequest) (api.Raw[tbgen.ProcessDto], error) {
	var out api.Raw[tbgen.ProcessDto]
	if err := c.PostJSON(ctx, "/processes", nil, body, &out); err != nil {
		return api.Raw[tbgen.ProcessDto]{}, err
	}
	out.V = normalizeProcess(out.V)
	return out, nil
}

// DeleteProcess deletes a process record and its logs (DELETE
// /processes/{id}). For a shell session it also ends the shell and removes
// every command that ran in it.
func (c *Client) DeleteProcess(ctx context.Context, id string) error {
	return c.Delete(ctx, "/processes/"+url.PathEscape(id))
}
