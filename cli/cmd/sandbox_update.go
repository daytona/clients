// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/spf13/cobra"
)

type sandboxUpdateFlags struct {
	labels         []string
	clearLabels    bool
	lifecycleTTL   secondsFlag
	onLifecycleTTL string
	idleTimeout    secondsFlag
	onIdleTimeout  string
	wakeOnRequest  bool
}

// sandboxUpdateFileKeys are the only top-level keys of `sandbox update -f`:
// the body is the CLI's composite of the labels and lifecycle-policy
// requests, not either wire body.
var sandboxUpdateFileKeys = []string{"labels", "lifecycle_policy"}

var sandboxLifecycleFlagNames = []string{"lifecycle-timeout", "on-lifecycle-timeout", "idle-timeout", "on-idle-timeout", "wake-on-request"}

func newSandboxUpdateCommand() *cobra.Command {
	flags := &sandboxUpdateFlags{}
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update sandbox labels or lifecycle",
		Long: "Update sandbox labels or lifecycle policy. Labels are replaced, not merged, except the name label:\n" +
			"labels.name (stamped by a named create) is kept unless the new set names it, and then it must match the sandbox name.\n" +
			"--file takes {\"labels\": {...}, \"lifecycle_policy\": {...}}; any other top-level key is rejected.\n" +
			"Examples:\n  daytona sandbox update <id> --label env=dev\n  daytona sandbox update <id> --idle-timeout 30m --on-idle-timeout delete\n  daytona sandbox update <id> --idle-timeout off\n  daytona sandbox update <id> --wake-on-request=false",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			fileBody, err := input.Load(a.Globals.File, os.Stdin, false)
			if err != nil {
				return err
			}
			if err := rejectUnknownKeys(fileBody, "--file", sandboxUpdateFileKeys...); err != nil {
				return err
			}
			labelUpdate := hasLabelUpdate(cmd, fileBody, *flags)
			lifecycleUpdate := hasLifecycleUpdate(cmd, fileBody)
			if !labelUpdate && !lifecycleUpdate {
				return cerr.Usage("nothing to update").WithHint("pass --label, --clear-labels, lifecycle flags, or --file")
			}
			var labelsBody gen.SetSandboxLabelsRequest
			if labelUpdate {
				labelsBody, err = buildSandboxLabelsBody(cmd, fileBody, *flags)
				if err != nil {
					return err
				}
			}
			var lifecycleBody gen.UpdateSandboxLifecyclePolicyRequest
			if lifecycleUpdate {
				lifecycleBody, err = buildSandboxLifecycleBody(cmd, fileBody, *flags)
				if err != nil {
					return err
				}
			}
			home, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			resolved, err := workload.ResolveSandbox(cmd.Context(), home, workload.NewCatalogCache(), args[0])
			if err != nil {
				return err
			}
			if lifecycleUpdate {
				persistent := resolved.Detail.Persistent != nil && *resolved.Detail.Persistent
				if err := validateLifecycleActions(string(resolved.Detail.Class), persistent, lifecycleBody); err != nil {
					return err
				}
			}
			if labelUpdate {
				if err := keepNameLabel(&labelsBody, resolved.Detail); err != nil {
					return err
				}
				var resp gen.SandboxLabels
				if err := resolved.Client.Do(cmd.Context(), http.MethodPut, fmt.Sprintf("/sandboxes/%s/labels", url.PathEscape(resolved.Detail.Id)), nil, labelsBody, &resp); err != nil {
					return err
				}
			}
			if lifecycleUpdate {
				var resp gen.SandboxLifecyclePolicy
				if err := resolved.Client.Do(cmd.Context(), http.MethodPatch, fmt.Sprintf("/sandboxes/%s/lifecycle-policy", url.PathEscape(resolved.Detail.Id)), nil, lifecycleBody, &resp); err != nil {
					return err
				}
			}
			return printSandboxDetail(cmd.Context(), args[0])
		},
	}
	f := cmd.Flags()
	f.BoolVar(&flags.wakeOnRequest, "wake-on-request", false, "start or resume on authenticated toolbox, SSH and private-preview requests (persistent Linux only); use =false to turn off")
	f.StringArrayVar(&flags.labels, "label", nil, "replacement label KEY=VALUE (repeatable)")
	f.BoolVar(&flags.clearLabels, "clear-labels", false, "remove every label except the name label")
	addSecondsFlag(f, &flags.lifecycleTTL, "lifecycle-timeout", "", "wall-clock lifetime (Go duration, e.g. 2h) until --on-lifecycle-timeout fires; restarts the countdown from now")
	f.StringVar(&flags.onLifecycleTTL, "on-lifecycle-timeout", "", "action when --lifecycle-timeout elapses: delete, stop on persistent non-GPU, or pause on persistent Linux")
	flags.idleTimeout.keywords = map[string]int64{"off": -1}
	flags.idleTimeout.min = minIdleSeconds
	addSecondsFlag(f, &flags.idleTimeout, "idle-timeout", "", "idle time (Go duration, at least 1m) until --on-idle-timeout fires; off clears the idle expiry")
	f.StringVar(&flags.onIdleTimeout, "on-idle-timeout", "", "action when --idle-timeout elapses: delete, stop on persistent non-GPU, or pause on persistent Linux")
	flagPlaceholder(f, "on-lifecycle-timeout", "ACTION")
	flagPlaceholder(f, "on-idle-timeout", "ACTION")
	addFileFlag(cmd, `JSON body {"labels": {...}, "lifecycle_policy": {...}} from a file (or - for stdin); explicit flags override its fields`)
	return cmd
}

func hasLifecycleUpdate(cmd *cobra.Command, fileBody input.Body) bool {
	for _, name := range sandboxLifecycleFlagNames {
		if cmd.Flags().Changed(name) {
			return true
		}
	}
	_, ok := fileBody["lifecycle_policy"]
	return ok
}

func buildSandboxLifecycleBody(cmd *cobra.Command, fileBody input.Body, flags sandboxUpdateFlags) (gen.UpdateSandboxLifecyclePolicyRequest, error) {
	hasOverride := false
	for _, name := range sandboxLifecycleFlagNames {
		if cmd.Flags().Changed(name) {
			hasOverride = true
			break
		}
	}
	// A null policy is replaced by the lifecycle flags when there are any; a
	// value that is not an object is malformed either way.
	if existing, ok := fileBody["lifecycle_policy"]; ok {
		switch existing.(type) {
		case nil:
			if !hasOverride {
				return gen.UpdateSandboxLifecyclePolicyRequest{}, cerr.Usage("\"lifecycle_policy\" is not nullable; omit it to keep the current value")
			}
		case map[string]any, input.Body:
		default:
			return gen.UpdateSandboxLifecyclePolicyRequest{}, cerr.Usage("\"lifecycle_policy\" must be an object")
		}
	}
	body := input.Body{}
	if existing, ok := fileBody["lifecycle_policy"].(map[string]any); ok {
		for key, value := range existing {
			body[key] = value
		}
	}
	if existing, ok := fileBody["lifecycle_policy"].(input.Body); ok {
		for key, value := range existing {
			body[key] = value
		}
	}
	workload.SetIfChanged(body, cmd.Flags(), "lifecycle-timeout", "timeout_seconds", flags.lifecycleTTL.seconds)
	workload.SetIfChanged(body, cmd.Flags(), "on-lifecycle-timeout", "on_timeout", flags.onLifecycleTTL)
	workload.SetIfChanged(body, cmd.Flags(), "idle-timeout", "idle_expiry_seconds", flags.idleTimeout.seconds)
	workload.SetIfChanged(body, cmd.Flags(), "on-idle-timeout", "on_idle_timeout", flags.onIdleTimeout)
	workload.SetIfChanged(body, cmd.Flags(), "wake-on-request", "wake_on_request", flags.wakeOnRequest)
	if err := input.RejectNulls(body, "timeout_seconds", "on_timeout", "idle_expiry_seconds", "on_idle_timeout", "wake_on_request"); err != nil {
		return gen.UpdateSandboxLifecyclePolicyRequest{}, err
	}
	return workload.DecodeBody[gen.UpdateSandboxLifecyclePolicyRequest](body)
}

// rejectUnknownKeys refuses a top-level key outside allowed. Keys match
// exactly: a differently cased key would otherwise be dropped silently.
func rejectUnknownKeys(body input.Body, what string, allowed ...string) error {
	for key := range body {
		known := false
		for _, a := range allowed {
			if key == a {
				known = true
				break
			}
		}
		if !known {
			return cerr.Usage("%s: unknown field %q (allowed: %s)", what, key, strings.Join(allowed, ", "))
		}
	}
	return nil
}
