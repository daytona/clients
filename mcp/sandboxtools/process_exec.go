// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type execInput struct {
	Command     string            `json:"command"`
	Cwd         string            `json:"cwd"`
	Env         map[string]string `json:"env"`
	WaitSeconds *wholeNumber      `json:"wait_seconds"`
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
	record, wait, err := c.startExec(ctx, request, input.Cwd == "", output)
	if err != nil {
		return c.failure(err)
	}
	id := record.ID
	// The create held for one round at most; the rest of the wait goes on in
	// /wait rounds.
	if record.State != "terminal" {
		if err = c.waitRounds(ctx, id, wait, output); err != nil {
			return c.startedFailure(id, err)
		}
	}
	waited := max(0, c.state.now().Sub(started))
	stopProgress()
	record, err = output.read(ctx, c, id, record)
	if err != nil {
		return c.startedFailure(id, err)
	}
	return output.result(record, outputDetails{
		Waited: waited, OS: c.env.OS, Activity: instructionInputs(c.env, info).Activity,
	})
}

// startedFailure is a failure after the command was started: it names the
// process, so the model reads its output instead of starting it again.
func (c *call) startedFailure(id string, err error) Result {
	result := c.failure(err)
	if text, ok := result.Tool.Content[0].(*mcp.TextContent); ok {
		code, message, _ := strings.Cut(text.Text, ": ")
		text.Text = clipError(code+": the command was started as process_id "+id+
			"; read it with sandbox_process_logs instead of running it again. "+message, errorBudget)
	}
	return result
}

// startExec creates the process, holding for its first round of wait. Without
// an explicit cwd, a missing default directory is created once and the create
// sent again with what is left of the wait. A create whose inline output was
// evicted finds its process by name and resumes after the eviction.
func (c *call) startExec(
	ctx context.Context, request execCreate, defaultCwd bool, output *processOutput,
) (processRecord, *processWait, error) {
	started := c.state.now()
	wait := &processWait{requested: request.Wait}
	record, err := c.createExec(ctx, request, output, wait)
	if defaultCwd && missingExecDirectory(err, request.Cwd) {
		output.chargeError(err)
		if repairErr := c.createExecDirectory(ctx, request.Cwd); repairErr != nil {
			return processRecord{}, nil, repairErr
		}
		request.Wait = max(0, request.Wait-c.state.now().Sub(started))
		wait = &processWait{requested: request.Wait}
		record, err = c.createExec(ctx, request, output, wait)
	}
	var guest *daemonError
	if err == nil || !errors.As(err, &guest) || guest.Status != 409 || guest.Code != "CURSOR_EXPIRED" {
		return record, wait, err
	}
	output.chargeError(err)
	record, err = c.findExec(ctx, request.Name, output)
	if err != nil {
		return processRecord{}, nil, err
	}
	cursor := guest.FirstAvailableCursor
	if cursor == "" {
		cursor = record.FirstAvailableCursor
	}
	return record, wait, output.resumeExpired(cursor)
}

// execDirectory is the create's cwd, "" for the daemon's default, and the
// sandbox metadata the result's activity guidance comes from.
func (c *call) execDirectory(ctx context.Context, path guestPath) (string, sandboxInfo, error) {
	if path != "" && !absolutePath(string(path), c.env.OS) {
		// The working directory's read gives the metadata too, the repeated
		// read's when it had to be repeated.
		info, err := c.workingDirectory(ctx)
		if err != nil {
			return "", info, err
		}
		cwd, err := joinWorkingDirectory(info.directory, path, c.env.OS)
		return cwd, info, err
	}
	info := c.state.sandboxInfo(ctx, c.env)
	if err := ctx.Err(); err != nil {
		return "", info, err
	}
	if path != "" {
		return string(path), info, nil
	}
	// A failed read, such as the quiet read of a sandbox still starting, only
	// means there is no working directory: the daemon's default applies, and
	// the create request waits for, or wakes, the sandbox.
	return info.directory, info, nil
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
	cwd, info, err := c.execDirectory(ctx, path)
	if err != nil {
		return execCreate{}, info, err
	}
	requested := 30 * time.Second
	if input.WaitSeconds != nil {
		requested = time.Duration(*input.WaitSeconds) * time.Second
	}
	if input.Background {
		requested = 2 * time.Second
	}
	var name [16]byte
	if _, err = rand.Read(name[:]); err != nil {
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
