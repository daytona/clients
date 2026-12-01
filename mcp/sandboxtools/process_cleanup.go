// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

func (c *call) processResult(ctx context.Context, result Result) Result {
	state, env := c.state, c.env
	previousRelease := result.release
	return result.withRelease(func() {
		if previousRelease != nil {
			previousRelease()
		}
		state.afterProcessCall(ctx, env, func(cleanupCtx context.Context, opts DoOptions) error {
			// Cleanup owns separate delivery tracking. It must never mutate the
			// completed call's delivery evidence while the server serializes it.
			cleanupCall := &call{state: state, env: env}
			return cleanupCall.cleanupProcesses(cleanupCtx, opts)
		})
	})
}

type processCleanupRecord struct {
	id       string
	exitedAt time.Time
}

func (c *call) cleanupProcesses(ctx context.Context, opts DoOptions) (resultErr error) {
	resp, err := c.do(ctx, requestSpec{
		Path: "/processes", Query: url.Values{"state": {"terminal"}, "kind": {"exec"}},
		Limit: fileLimit, Quiet: opts.Quiet,
	})
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	recent := make([]processCleanupRecord, 0, 101)
	err = scanProcessList(newJSONScanner(resp.Body), func(p processRecord) error {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		if p.Kind != "exec" || p.State != "terminal" || p.ExitedAt == nil || !ownsProcessName(p.Name) {
			return nil
		}
		entry := processCleanupRecord{id: p.ID, exitedAt: *p.ExitedAt}
		index, _ := slices.BinarySearchFunc(recent, entry, compareCleanupRecords)
		recent = slices.Insert(recent, index, entry)
		if len(recent) <= 100 {
			return nil
		}
		candidate := recent[0]
		recent = slices.Delete(recent, 0, 1)
		if !candidate.exitedAt.Before(recent[0].exitedAt) {
			return nil
		}
		return c.deleteProcessRecord(ctx, candidate.id, opts)
	})
	if errors.Is(err, ErrBodyLimit) || errors.Is(err, context.DeadlineExceeded) {
		if c.state.logger != nil {
			c.state.logger.WarnContext(ctx, "Process cleanup list was incomplete",
				slog.String(cleanupReasonKey, "incomplete_list"), slog.String(cleanupSandboxKey, c.env.SandboxID))
		}
		return nil
	}
	return err
}

func compareCleanupRecords(a, b processCleanupRecord) int {
	return a.exitedAt.Compare(b.exitedAt)
}

func (c *call) deleteProcessRecord(ctx context.Context, id string, opts DoOptions) error {
	resp, err := c.do(ctx, requestSpec{Method: http.MethodDelete, Path: "/processes/" + id, Quiet: opts.Quiet})
	if err != nil {
		var guest *daemonError
		if errors.As(err, &guest) && guest.Status == http.StatusNotFound && guest.Code == "PROCESS_NOT_FOUND" {
			return nil
		}
		return err
	}
	return resp.Body.Close()
}

func ownsProcessName(name string) bool {
	if len(name) != 36 || !strings.HasPrefix(name, "mcp-") {
		return false
	}
	for _, ch := range name[4:] {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}
