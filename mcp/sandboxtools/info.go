// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

func (s *State) sandboxInfo(ctx context.Context, env Env) sandboxInfo {
	if err := ctx.Err(); err != nil {
		return sandboxInfo{err: err}
	}
	// One answer for the key and the read, so a quiet entry is filled only by
	// a quiet read.
	quiet := env.Daemon.QuietReads()
	key := infoKey{env.sandboxKey(), env.OS, quiet}
	entry, start, ready := s.reserveInfo(key)
	if start {
		// One caller cannot cancel another's read. The final departing waiter
		// cancels it, and the shared read always has a three-second ceiling.
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		s.mu.Lock()
		entry.cancel = cancel
		s.mu.Unlock()
		go func() {
			defer cancel()
			value, ttl := readInfo(readCtx, env, quiet)
			s.finishInfo(entry, value, ttl)
		}()
	}
	if ready != nil {
		defer s.releaseInfo(entry)
		select {
		case <-ctx.Done():
			return sandboxInfo{err: ctx.Err()}
		case <-ready:
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return sandboxInfo{err: err}
	}
	return entry.value
}

func readInfo(ctx context.Context, env Env, quiet bool) (info sandboxInfo, ttl time.Duration) {
	c := call{env: env}
	resp, err := c.do(ctx, requestSpec{Path: "/info", Quiet: quiet})
	if err != nil {
		var outcome *OutcomeError
		if errors.As(err, &outcome) {
			return sandboxInfo{err: outcome}, 0
		}
		return sandboxInfo{}, infoFailureTTL(err, quiet)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			info, ttl = sandboxInfo{}, infoFailureTTL(closeErr, quiet)
		}
	}()
	scanner := newJSONScanner(resp.Body)
	data, err := scanner.value(jsonLimit)
	if err != nil {
		return sandboxInfo{}, infoFailureTTL(err, quiet)
	}
	if err = scanner.finish(); err != nil {
		return sandboxInfo{}, infoFailureTTL(err, quiet)
	}
	var wire struct {
		WorkDir     string `json:"workDir"`
		UserHomeDir string `json:"userHomeDir"`
		BuildTime   string `json:"buildTime"`
	}
	if err = json.Unmarshal(data, &wire); err != nil {
		return sandboxInfo{}, 30 * time.Second
	}
	directory := wire.WorkDir
	if env.OS == OSMacOS || directory == "/" || directory == "/root" {
		directory = wire.UserHomeDir
	}
	if _, err = parsePath(directory, 256); err != nil || !absolutePath(directory, env.OS) {
		return sandboxInfo{}, 30 * time.Second
	}
	build, err := time.Parse(time.RFC3339, wire.BuildTime)
	if err != nil {
		build = time.Time{}
	}
	return sandboxInfo{directory: directory, buildTime: build, usable: true}, 10 * time.Minute
}

func infoFailureTTL(err error, quiet bool) time.Duration {
	var outcome *OutcomeError
	switch {
	case errors.As(err, &outcome), errors.Is(err, context.Canceled):
		return 0
	case !quiet && errors.Is(err, context.DeadlineExceeded):
		return 0
	default:
		return 30 * time.Second
	}
}

// InputsFor determines instruction selectors without waking a sandbox.
// With a non-quiet daemon it performs no read, even on a cold cache.
func InputsFor(ctx context.Context, st *State, env Env) InstructionInputs {
	var info sandboxInfo
	if env.Daemon.QuietReads() {
		info = st.sandboxInfo(ctx, env)
	}
	return instructionInputs(env, info)
}

func instructionInputs(env Env, info sandboxInfo) InstructionInputs {
	tools := ToolsNone
	switch {
	case env.Grant.Exec && env.Grant.FS:
		tools = ToolsBoth
	case env.Grant.Exec:
		tools = ToolsExec
	case env.Grant.FS:
		tools = ToolsFS
	}
	activity := ActivityCalls
	cutoff := time.Date(2026, time.October, 9, 0, 0, 0, 0, time.UTC)
	if env.OS != OSMacOS && info.usable && !info.buildTime.Before(cutoff) {
		switch env.Hold {
		case HoldOn:
			activity = ActivityProcess
		case HoldUnknown:
			activity = ActivityUnknown
		case HoldOff:
			activity = ActivityCalls
		}
	}
	return InstructionInputs{OS: env.OS, Tools: tools, Workdir: info.directory != "", Activity: activity}
}
