// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

type execInput struct {
	Command     string            `json:"command"`
	Cwd         string            `json:"cwd"`
	Env         map[string]string `json:"env"`
	WaitSeconds *int              `json:"wait_seconds"`
	Background  bool              `json:"background"`
}

type execCreate struct {
	Kind         string            `json:"kind"`
	ShellCommand string            `json:"shellCommand"`
	Cwd          string            `json:"cwd,omitempty"`
	Env          map[string]string `json:"env"`
	Name         string            `json:"name"`
	KeepLogs     string            `json:"keepLogs"`
	Wait         time.Duration     `json:"-"`
}

func init() { handlers["sandbox_exec"] = execProcess }

func execProcess(ctx context.Context, c *call, raw json.RawMessage) (result Result) {
	defer func() { result = c.processResult(ctx, result) }()
	var input execInput
	if err := decodeArgs(raw, &input); err != nil {
		return c.failure(err)
	}
	request, info, err := input.prepare(ctx, c)
	if err != nil {
		return c.failure(err)
	}
	output, err := newProcessOutput("")
	if err != nil {
		return c.failure(err)
	}
	started := c.state.now()
	stopProgress := startProgress(ctx, c.progress)
	defer stopProgress()
	record, err := c.createExec(ctx, request, output)
	if input.Cwd == "" && missingExecDirectory(err, request.Cwd) {
		if repairErr := c.createExecDirectory(ctx, request.Cwd); repairErr != nil {
			return c.failure(repairErr)
		}
		request.Wait = max(0, request.Wait-c.state.now().Sub(started))
		record, err = c.createExec(ctx, request, output)
	}
	waited := max(0, c.state.now().Sub(started))
	stopProgress()
	if err != nil {
		var guest *daemonError
		if !errors.As(err, &guest) || guest.Status != 409 || guest.Code != "CURSOR_EXPIRED" {
			return c.failure(err)
		}
		record, err = c.findExec(ctx, request.Name, output)
		if err != nil {
			return c.failure(err)
		}
		cursor := guest.FirstAvailableCursor
		if cursor == "" {
			cursor = record.FirstAvailableCursor
		}
		if err = output.resumeExpired(cursor); err != nil {
			return c.failure(err)
		}
	}
	record, err = output.read(ctx, c, record.ID)
	if err != nil {
		return c.failure(err)
	}
	return output.result(record, outputDetails{
		Waited: waited, OS: c.env.OS, Activity: instructionInputs(c.env, info).Activity,
	})
}

func (input execInput) prepare(ctx context.Context, c *call) (execCreate, sandboxInfo, error) {
	var path guestPath
	if input.Cwd != "" {
		var err error
		path, err = parsePath(input.Cwd, 4096)
		if err != nil {
			return execCreate{}, sandboxInfo{}, err
		}
	}
	info := c.state.sandboxInfo(ctx, c.env)
	if err := ctx.Err(); err != nil {
		return execCreate{}, info, err
	}
	// A failed read, such as the quiet read of a sandbox still starting, only
	// means there is no working directory: the daemon's default applies, and
	// the create request below waits for, or wakes, the sandbox.
	cwd := info.directory
	switch {
	case path == "":
	case absolutePath(string(path), c.env.OS):
		cwd = string(path)
	default:
		// The working directory's read also gives the metadata the result's
		// activity guidance comes from, when it had to be repeated.
		resolved, err := c.workingDirectory(ctx)
		if err != nil {
			return execCreate{}, info, err
		}
		info = resolved
		if cwd, err = joinWorkingDirectory(info.directory, path, c.env.OS); err != nil {
			return execCreate{}, info, err
		}
	}
	requested := 30 * time.Second
	if input.WaitSeconds != nil {
		requested = time.Duration(*input.WaitSeconds) * time.Second
	}
	if input.Background {
		requested = 2 * time.Second
	}
	var name [16]byte
	if _, err := rand.Read(name[:]); err != nil {
		return execCreate{}, info, err
	}
	request := execCreate{
		Kind: "exec", ShellCommand: input.Command, Cwd: cwd, Env: input.Env,
		Name: "mcp-" + hex.EncodeToString(name[:]), KeepLogs: "until_cleanup", Wait: requested,
	}
	if request.Env == nil {
		request.Env = map[string]string{}
	}
	return request, info, nil
}
