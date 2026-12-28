// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	toolboxclient "github.com/daytona/clients/cli/internal/toolbox"
	"github.com/daytona/clients/cli/internal/workload"
)

// restartInPlaceStatus is the status a restart is accepted with when the
// sandbox reboots in place (a GPU sandbox that runs in a virtual machine): it
// stays running through the reboot, and its toolbox answers again once the
// rebooted guest is up.
const restartInPlaceStatus = "running"

// restartsInPlace reports whether the restart's acceptance names a reboot in
// place. An acceptance without a status string (missing, null or another
// type) breaks the contract and is refused, as in the SDKs, since it does not
// say which wait applies.
func restartsInPlace(result any) (bool, error) {
	accepted, ok := result.(api.Raw[gen.AsyncOperation])
	if !ok {
		return false, nil
	}
	var fields map[string]json.RawMessage
	var status *string
	if json.Unmarshal(accepted.JSON, &fields) != nil || json.Unmarshal(fields["status"], &status) != nil || status == nil {
		return false, cerr.New(cerr.ExitFailure, "the restart response has no status")
	}
	return *status == restartInPlaceStatus, nil
}

// restartFailedCodes are the toolbox answers that end the wait of a reboot in
// place with one read of the sandbox: not running, and failed to start (the
// answer after a reboot that failed).
var restartFailedCodes = map[string]bool{api.CodeSandboxNotRunning: true, api.CodeSandboxStartFailed: true}

// staleReadProbeSpacing is the pause before the toolbox is probed again
// after a read from before the reboot.
const staleReadProbeSpacing = 500 * time.Millisecond

// waitForRebootedSandbox waits until the toolbox of a sandbox that reboots in
// place answers again, then reads the sandbox, all within timeout. A toolbox
// that answers that the sandbox is not running, or that it failed to start,
// is checked with one read: a status other than running (the reboot failed)
// is a conflict, else the toolbox's error stands. A read below wake's fence
// (nil: an older server) is from before the reboot and is no answer: the
// toolbox is probed again within timeout, and a timeout carries its answer.
func waitForRebootedSandbox(
	ctx context.Context, resolved workload.ResolvedSandbox, timeout time.Duration, command string, wake *workload.Wake,
) (api.Raw[gen.Sandbox], error) {
	target, err := toolboxclient.TargetFromDetail(resolved.Detail, resolved.Client.ConfiguredURL)
	if err != nil {
		return api.Raw[gen.Sandbox]{}, err
	}
	toolClient, err := scopedToolboxClient(resolved.Client, target, command)
	if err != nil {
		return api.Raw[gen.Sandbox]{}, err
	}
	deadline := time.Now().Add(timeout)
	readCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	path := fmt.Sprintf("/sandboxes/%s", url.PathEscape(resolved.Detail.Id))
	rebootTimedOut := func(answer error) error {
		return cerr.Wrap(cerr.ExitTimeout, answer, "timed out after %s waiting for the sandbox's toolbox to answer", timeout).
			WithHint("the sandbox may still be rebooting; check it with `daytona sandbox get`, or wait longer with a larger --timeout")
	}
	// answered is the toolbox's last answer before a read from before the
	// reboot: a later pass that runs out of time reports it.
	var answered error
	for {
		waitErr := toolClient.WaitReachable(ctx, time.Until(deadline))
		var daemon *toolboxclient.DaemonError
		if waitErr != nil && !(errors.As(waitErr, &daemon) && restartFailedCodes[daemon.Code]) {
			if answered != nil && ctx.Err() == nil && cerr.ExitCode(waitErr) == cerr.ExitTimeout {
				return api.Raw[gen.Sandbox]{}, rebootTimedOut(answered)
			}
			return api.Raw[gen.Sandbox]{}, waitErr
		}
		var detail api.Raw[gen.Sandbox]
		_, err = workload.RetryRead(readCtx, deadline, timeout, func(ctx context.Context) error {
			return resolved.Client.Do(ctx, http.MethodGet, path, nil, nil, &detail)
		})
		if err != nil {
			if ctx.Err() == nil && readCtx.Err() != nil {
				return api.Raw[gen.Sandbox]{}, cerr.Wrap(cerr.ExitTimeout, err, "timed out after %s reading sandbox %s after its restart", timeout, resolved.Detail.Id).
					WithHint("the server keeps working; check on it with `daytona sandbox get`, or wait longer with a larger --timeout")
			}
			return api.Raw[gen.Sandbox]{}, err
		}
		if waitErr == nil {
			return detail, nil
		}
		stale := wake != nil && detail.V.Version != nil && *detail.V.Version < wake.Fence
		if !stale && detail.V.Status == restartInPlaceStatus {
			return api.Raw[gen.Sandbox]{}, waitErr
		}
		if !stale {
			if detail.V.Error != nil && *detail.V.Error != "" {
				return api.Raw[gen.Sandbox]{}, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running: %s", resolved.Detail.Id, detail.V.Status, *detail.V.Error)
			}
			return api.Raw[gen.Sandbox]{}, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running", resolved.Detail.Id, detail.V.Status)
		}
		answered = waitErr
		pause := min(staleReadProbeSpacing, time.Until(deadline))
		timer := time.NewTimer(max(pause, 0))
		select {
		case <-ctx.Done():
			timer.Stop()
			return api.Raw[gen.Sandbox]{}, cerr.FromContext(ctx)
		case <-timer.C:
		}
		if !time.Now().Before(deadline) {
			return api.Raw[gen.Sandbox]{}, rebootTimedOut(waitErr)
		}
	}
}
