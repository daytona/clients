// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"time"
)

func init() { handlers["sandbox_process_logs"] = handleProcessLogs }

func handleProcessLogs(ctx context.Context, c *call, raw json.RawMessage) (result Result) {
	defer func() { result = c.processResult(ctx, result) }()
	var input struct {
		ProcessID   string      `json:"process_id"`
		Cursor      string      `json:"cursor"`
		WaitSeconds wholeNumber `json:"wait_seconds"`
	}
	if err := decodeArgs(raw, &input); err != nil {
		return c.failure(err)
	}
	output, err := newProcessOutput(input.Cursor)
	if err != nil {
		return c.failure(err)
	}
	// A name is resolved to the process once, as kill does: the daemon
	// releases a name when its process exits, so a later request by name
	// would miss a process that ended during this call.
	known, parsed, err := c.readProcess(ctx, input.ProcessID, logParseLimit-output.parsedBytes)
	output.parsedBytes += parsed
	if err != nil {
		return c.failure(err)
	}
	waited, err := c.waitProcess(ctx, known.ID, time.Duration(input.WaitSeconds)*time.Second, output)
	if err != nil {
		return c.failure(err)
	}
	record, err := output.read(ctx, c, known.ID, known)
	if err != nil {
		return c.failure(err)
	}
	details := outputDetails{Waited: waited, OS: c.env.OS}
	if record.State != "terminal" {
		info := c.state.sandboxInfo(ctx, c.env)
		details.Activity = instructionInputs(c.env, info).Activity
	}
	return output.result(record, details)
}
