// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/wait"
)

type SandboxWaitOptions struct {
	ID                  string
	Target              string
	Timeout             time.Duration
	AllowInitialStopped bool
	// A macOS pause the Mac cannot finish puts the sandbox back to running. The pause POST commits
	// pausing before it answers, and the API holds `?wait=paused` through pausing, so any running
	// answer after the POST is that failed pause: a conflict, as in the SDKs' macOS pause.
	RunningAgainFails bool
	// A macOS fork of a running source rests stopped until its disk is ready,
	// then starts: a wait for running must continue past stopping/stopped.
	StoppedPassed bool
	// A restart begins and ends running: a running answer counts only after the
	// sandbox was seen leaving running, and the stop before its start (stopping,
	// stopped) is expected. Once the start has begun, stopped or paused is its
	// failure.
	Restart bool
}

func ParseTimeout(raw string) (time.Duration, error) {
	timeout, err := time.ParseDuration(raw)
	if err != nil {
		return 0, cerr.Usage("invalid --timeout %q: %v", raw, err)
	}
	if timeout <= 0 {
		return 0, cerr.Usage("--timeout must be greater than zero")
	}
	return timeout, nil
}

func WaitForSandbox(ctx context.Context, client *api.Client, options SandboxWaitOptions) (api.Raw[gen.Sandbox], error) {
	// The API answers a wait for anything but a sandbox status with 400.
	if !gen.SandboxStatus(options.Target).Valid() {
		return api.Raw[gen.Sandbox]{}, cerr.Usage("cannot wait for %q: not a sandbox status", options.Target)
	}
	queryKey := "wait"
	if options.Target == "stopped" || options.Target == "deleted" {
		queryKey = "wait_exact"
	}
	// A wait-for-running that OBSERVES the sandbox drop into stopping/stopped
	// has lost its race and should say so — but the first observation may
	// legitimately be the state we are leaving: `start` on a stopped sandbox
	// long-polls `?wait=running`, and the server answers at once with the
	// still-`stopped` status before the transition becomes visible. So a settled
	// state counts as a conflict only after the sandbox was seen somewhere
	// else first.
	var seenProgress bool
	// For a restart: whether the sandbox was seen leaving running, and whether
	// its start was seen beginning.
	var leftRunning, restartStarting bool
	interval := 200 * time.Millisecond
	if options.StoppedPassed {
		// Disk preparation can return stopped immediately instead of long-polling.
		interval = time.Second
	}
	return wait.Until(ctx, options.Timeout, interval,
		func(ctx context.Context, remaining time.Duration) (api.Raw[gen.Sandbox], error) {
			var detail api.Raw[gen.Sandbox]
			query := url.Values{
				queryKey:     {options.Target},
				"timeout_ms": {strconv.FormatInt(longPollMillis(remaining), 10)},
			}
			if options.Restart && !leftRunning {
				// A long poll for running would answer with the running the
				// restart begins in.
				query = nil
			}
			err := client.Do(ctx, http.MethodGet, fmt.Sprintf("/sandboxes/%s", url.PathEscape(options.ID)), query, nil, &detail)
			return detail, err
		},
		func(raw api.Raw[gen.Sandbox]) (bool, error) {
			detail := raw.V
			if options.Restart {
				return restartObserved(options, detail, &leftRunning, &restartStarting)
			}
			if detail.Status == options.Target {
				return true, nil
			}
			if detail.Status == "running" && options.RunningAgainFails {
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			}
			switch detail.Status {
			case "failed", "lost":
				if detail.Error != nil && *detail.Error != "" {
					return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s: %s", options.ID, detail.Status, options.Target, *detail.Error)
				}
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			case "deleted":
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			case "deleting":
				if options.Target == "deleted" {
					return false, nil
				}
				return false, cerr.New(cerr.ExitConflict, "sandbox %s is being deleted, will not reach %s", options.ID, options.Target)
			case "stopping", "stopped":
				if options.Target != "running" {
					return false, nil
				}
				if options.StoppedPassed {
					return false, nil
				}
				// A start's first reads can still show the sandbox resting or,
				// for a paused macOS cold start, its stop before the boot.
				if options.AllowInitialStopped && !seenProgress {
					return false, nil
				}
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			case "paused":
				if !options.AllowInitialStopped {
					seenProgress = true
					return false, nil
				}
				if !seenProgress {
					return false, nil
				}
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			default:
				seenProgress = true
				return false, nil
			}
		},
		nil,
	)
}

// restartObserved decides a restart's wait on one read of the sandbox.
func restartObserved(options SandboxWaitOptions, detail gen.Sandbox, leftRunning, starting *bool) (bool, error) {
	switch detail.Status {
	case "running":
		return *leftRunning, nil
	case "stopping":
		*leftRunning = true
		return false, nil
	case "stopped":
		*leftRunning = true
		if *starting {
			if detail.Error != nil && *detail.Error != "" {
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached stopped, not running: %s", options.ID, *detail.Error)
			}
			return false, cerr.New(cerr.ExitConflict, "sandbox %s reached stopped, not running", options.ID)
		}
		return false, nil
	case "queued", "pending", "assigned", "booting":
		*leftRunning, *starting = true, true
		return false, nil
	case "paused":
		if *starting {
			return false, cerr.New(cerr.ExitConflict, "sandbox %s reached paused, not running", options.ID)
		}
		return false, nil
	case "failed", "lost":
		if detail.Error != nil && *detail.Error != "" {
			return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running: %s", options.ID, detail.Status, *detail.Error)
		}
		return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running", options.ID, detail.Status)
	case "deleted":
		return false, cerr.New(cerr.ExitConflict, "sandbox %s reached deleted, not running", options.ID)
	case "deleting":
		return false, cerr.New(cerr.ExitConflict, "sandbox %s is being deleted, will not reach running", options.ID)
	default:
		return false, nil
	}
}

func WaitForImage(ctx context.Context, client *api.Client, id string, timeout time.Duration) (api.Raw[gen.Image], error) {
	var requestErr error
	image, err := wait.Until(ctx, timeout, 200*time.Millisecond,
		func(ctx context.Context, remaining time.Duration) (api.Raw[gen.Image], error) {
			var image api.Raw[gen.Image]
			query := url.Values{
				"wait":       {"ready"},
				"timeout_ms": {strconv.FormatInt(longPollMillis(remaining), 10)},
			}
			err := client.Do(ctx, http.MethodGet, fmt.Sprintf("/images/%s", url.PathEscape(id)), query, nil, &image)
			requestErr = err
			return image, err
		},
		func(image api.Raw[gen.Image]) (bool, error) {
			if image.V.Status == "ready" {
				return true, nil
			}
			if image.V.Status == "failed" || image.V.Status == "error" {
				message := fmt.Sprintf("image %s reached %s, not ready", id, image.V.Status)
				if image.V.Error != nil && *image.V.Error != "" {
					message += ": " + *image.V.Error
				}
				// Older contracts have no typed error_code; retain it when a
				// newer server records one without changing the exit code.
				var detail struct {
					ErrorCode string `json:"error_code"`
				}
				if json.Unmarshal(image.JSON, &detail) == nil && detail.ErrorCode != "" {
					message += " (" + detail.ErrorCode + ")"
				}
				return false, cerr.New(cerr.ExitFailure, "%s", message)
			}
			return false, nil
		},
		nil,
	)
	if cerr.ExitCode(err) == cerr.ExitTimeout && ctx.Err() == nil && !errors.Is(err, requestErr) {
		return image, cerr.Wrap(cerr.ExitTimeout, err, "timed out after %s waiting for image %s to become ready; check it with daytona image get %s", timeout, id, id).
			WithHint("%s", cerr.DetailsOf(err).Hint)
	}
	return image, err
}

func WaitForSnapshot(ctx context.Context, client *api.Client, id string, timeout time.Duration) (api.Raw[gen.Snapshot], error) {
	var requestErr error
	snapshot, err := wait.Until(ctx, timeout, 200*time.Millisecond,
		func(ctx context.Context, remaining time.Duration) (api.Raw[gen.Snapshot], error) {
			var snapshot api.Raw[gen.Snapshot]
			query := url.Values{
				"wait":       {"ready"},
				"timeout_ms": {strconv.FormatInt(longPollMillis(remaining), 10)},
			}
			err := client.Do(ctx, http.MethodGet, fmt.Sprintf("/snapshots/%s", url.PathEscape(id)), query, nil, &snapshot)
			requestErr = err
			return snapshot, err
		},
		func(snapshot api.Raw[gen.Snapshot]) (bool, error) {
			if snapshot.V.Status == "ready" {
				return true, nil
			}
			if snapshot.V.Status == "failed" {
				if snapshot.V.Error != nil && *snapshot.V.Error != "" {
					return false, cerr.New(cerr.ExitFailure, "snapshot %s reached failed, not ready: %s", id, *snapshot.V.Error)
				}
				return false, cerr.New(cerr.ExitFailure, "snapshot %s reached failed, not ready", id)
			}
			return false, nil
		},
		nil,
	)
	if cerr.ExitCode(err) == cerr.ExitTimeout && ctx.Err() == nil && !errors.Is(err, requestErr) {
		return snapshot, cerr.Wrap(cerr.ExitTimeout, err, "timed out after %s waiting for snapshot %s to become ready; check it with daytona snapshot get %s", timeout, id, id).
			WithHint("%s", cerr.DetailsOf(err).Hint)
	}
	return snapshot, err
}

func longPollMillis(timeout time.Duration) int64 {
	chunk := timeout
	if chunk > 55*time.Second {
		chunk = 55 * time.Second
	}
	if chunk < 0 {
		chunk = 0
	}
	if chunk == 0 {
		return 0
	}
	return int64((chunk + time.Millisecond - 1) / time.Millisecond)
}
