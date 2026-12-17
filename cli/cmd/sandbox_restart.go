// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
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
// place.
func restartsInPlace(result any) bool {
	accepted, ok := result.(api.Raw[gen.AsyncOperation])
	return ok && accepted.V.Status == restartInPlaceStatus
}

// waitForRebootedSandbox waits until the toolbox of a sandbox that reboots in
// place answers again, then reads the sandbox. A toolbox that answers that the
// sandbox is not running ends the wait with one read: a status other than
// running (the reboot failed) is a conflict, else the toolbox's error stands.
func waitForRebootedSandbox(ctx context.Context, resolved workload.ResolvedSandbox, timeout time.Duration) (api.Raw[gen.Sandbox], error) {
	target, err := toolboxclient.TargetFromDetail(resolved.Detail)
	if err != nil {
		return api.Raw[gen.Sandbox]{}, err
	}
	// GET /version is a metadata route: a token granting no operation reaches it.
	waitErr := scopedToolboxClient(resolved.Client, target, []string{}).WaitReachable(ctx, timeout)
	var daemon *toolboxclient.DaemonError
	if waitErr != nil && !(errors.As(waitErr, &daemon) && daemon.Code == api.CodeSandboxNotRunning) {
		return api.Raw[gen.Sandbox]{}, waitErr
	}
	var detail api.Raw[gen.Sandbox]
	path := fmt.Sprintf("/sandboxes/%s", url.PathEscape(resolved.Detail.Id))
	if err := resolved.Client.Do(ctx, http.MethodGet, path, nil, nil, &detail); err != nil {
		return api.Raw[gen.Sandbox]{}, err
	}
	if waitErr == nil {
		return detail, nil
	}
	if detail.V.Status == restartInPlaceStatus {
		return api.Raw[gen.Sandbox]{}, waitErr
	}
	if detail.V.Error != nil && *detail.V.Error != "" {
		return api.Raw[gen.Sandbox]{}, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running: %s", resolved.Detail.Id, detail.V.Status, *detail.V.Error)
	}
	return api.Raw[gen.Sandbox]{}, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running", resolved.Detail.Id, detail.V.Status)
}
