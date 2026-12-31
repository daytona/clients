// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"fmt"
	"net/http"
	"net/url"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

func newSandboxForkCommand() *cobra.Command {
	name := ""
	idempotencyKey := ""
	memory := false
	createTimeout := &secondsFlag{}
	cmd := newSandboxActionCommand("fork", func(cmd *cobra.Command, resolved workload.ResolvedSandbox) (any, string, string, error) {
		macos := resolved.Detail.Class == workload.ClassMacOS
		if resolved.Detail.Class == workload.ClassGPU {
			return nil, "", "", cerr.New(cerr.ExitConflict, "cannot fork sandbox %s: a GPU sandbox cannot be forked", resolved.Detail.Id)
		}
		if resolved.Detail.Class != workload.ClassLinux && resolved.Detail.Class != workload.ClassWindows && !macos {
			return nil, "", "", cerr.New(cerr.ExitConflict, "cannot fork sandbox %s with unknown class %s", resolved.Detail.Id, resolved.Detail.Class)
		}
		memorySet := cmd.Flags().Changed("memory")
		if macos && memorySet && memory {
			return nil, "", "", cerr.Usage("a macOS fork copies the disk only; --memory is not supported for macOS").
				WithHint("omit --memory, or pass --memory=false")
		}
		timeoutSet := cmd.Flags().Changed("create-timeout")
		body := (*gen.ForkSandboxRequest)(nil)
		if cmd.Flags().Changed("name") || memorySet || timeoutSet {
			body = &gen.ForkSandboxRequest{}
			if cmd.Flags().Changed("name") {
				body.Name = &name
			}
			if memorySet {
				body.Memory = &memory
			}
			if timeoutSet {
				body.CreateTimeoutSeconds = &createTimeout.seconds
			}
		}
		key := idempotencyKey
		if !cmd.Flags().Changed("idempotency-key") {
			key = uuid.NewString()
		}
		headers := http.Header{"Idempotency-Key": {key}}
		attempts := 0
		var resp api.Raw[gen.ForkSandboxOperation]
		if err := retrySandboxTransition(cmd.Context(), func() error {
			attempts++
			return resolved.Client.DoWithHeaders(cmd.Context(), http.MethodPost, fmt.Sprintf("/sandboxes/%s/fork", url.PathEscape(resolved.Detail.Id)), nil, headers, body, &resp)
		}); err != nil {
			return nil, "", "", withRetryKeyHint(err, key)
		}
		status := resolved.Detail.Status
		if attempts > 1 && !FromContext(cmd.Context()).Globals.NoWait {
			// A transition refusal invalidates the pre-loop source status.
			// Read once after acceptance, on the already resolved region client.
			var source gen.Sandbox
			if err := resolved.Client.Do(cmd.Context(), http.MethodGet, "/sandboxes/"+url.PathEscape(resolved.Detail.Id), nil, nil, &source); err != nil {
				return nil, "", "", createdButUnreadable(resp.V.Id, err)
			}
			status = source.Status
		}
		// Running sources bring the fork up. A memory fork of a paused
		// Linux or Windows source rests paused; every other fork (disk only: macOS,
		// --memory=false, a stopped source) rests stopped, as in the SDKs.
		waitFor := "stopped"
		switch {
		case status == "running":
			waitFor = "running"
		case !macos && status == "paused" && (!memorySet || memory):
			waitFor = "paused"
		}
		return resp, resp.V.Id, waitFor, nil
	})
	cmd.Flags().StringVar(&name, "name", "", "fork name")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key")
	createTimeout.keywords = map[string]int64{"max": -1}
	addSecondsFlag(cmd.Flags(), createTimeout, "create-timeout", "", "how long the fork may take to be placed and reach running (Go duration; max = the deployment's maximum); server default the organization's default queue timeout when one is set, otherwise one day. "+
		"When it passes, the fork is removed or ends failed with queue_timed_out (exit code 8)")
	cmd.PreRunE = func(cmd *cobra.Command, _ []string) error {
		if cmd.Flags().Changed("idempotency-key") {
			return checkIdempotencyKey(idempotencyKey, "--idempotency-key")
		}
		return nil
	}
	cmd.Flags().BoolVar(&memory, "memory", false, "include the source's memory, so the fork continues its running processes (the default on Linux); --memory=false copies only the disk and does not pause the source; a macOS fork is always disk only; a Windows fork always copies memory")
	cmd.Long = "Fork a sandbox.\nA sandbox still starting, stopping or pausing is retried for up to 30 seconds before the fork is accepted." +
		"\nRetry with the same source, options and --idempotency-key to get the same fork. By default, each invocation uses a fresh key." +
		sandboxActionPersistenceNote("fork") + "\nA sandbox with attached volumes cannot fork (409).\nExample:\n  daytona sandbox fork <id>"
	return cmd
}
