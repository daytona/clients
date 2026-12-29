// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/daytona/clients/cli/internal/api"

	"github.com/spf13/cobra"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/daytona/clients/cli/internal/workload"
)

func newSandboxStartCommand() *cobra.Command { return newSandboxWakeCommand("start") }

// newSandboxWakeCommand is start, resume or restart: each takes the optional
// --queue-timeout, sent only when given.
func newSandboxWakeCommand(verb string) *cobra.Command {
	queueTimeout := &secondsFlag{keywords: map[string]int64{"max": -1}}
	cmd := newSandboxActionCommand(verb, func(cmd *cobra.Command, resolved workload.ResolvedSandbox) (any, string, string, error) {
		var body any
		if cmd.Flags().Changed("queue-timeout") {
			body = map[string]int64{"queue_timeout_seconds": queueTimeout.seconds}
		}
		return sandboxJobActionWithBody[gen.AsyncOperation](cmd, resolved, verb, body)
	})
	addSecondsFlag(cmd.Flags(), queueTimeout, "queue-timeout", "",
		"how long the "+verb+" may wait in the queue for capacity (Go duration; max = the deployment's maximum); server default one day, capped by the deployment. "+
			"When it passes the sandbox returns to "+map[bool]string{true: "paused", false: "stopped"}[verb == "resume"]+" with its data (exit code 8); 'daytona sandbox stop' cancels a pending "+verb)
	return cmd
}

// confirmMacStartPurchase covers starts outside an included region. Auto-reserve
// can buy a Mac when the organization holds no live reservation there.
func confirmMacStartPurchase(cmd *cobra.Command, resolved workload.ResolvedSandbox) error {
	a := FromContext(cmd.Context())
	region := resolved.Detail.RegionId
	fetch := func(ctx context.Context, cursor string) (output.List[api.Raw[gen.MacReservation]], error) {
		return getRawList[gen.MacReservation](ctx, resolved.Client, "/reservations", listQuery(pageFlags{limit: maxPageLimit}, cursor), "reservations")
	}
	reservations, err := collectPaged(cmd.Context(), "", fetch)
	if err == nil {
		for _, r := range reservations.Items {
			if r.V.RegionId == region && liveMacReservation(string(r.V.Status)) {
				return nil
			}
		}
	}
	return a.Confirm("buy", "a 24-hour Mac reservation in "+region+" billed to the organization if needed to start this sandbox (auto-reserve buys one when the organization holds none in the region)")
}

// liveMacReservation reports whether a reservation in this status can still
// serve a start, so that the start buys none.
func liveMacReservation(status string) bool {
	switch status {
	case "pending_charge", "pending_mac", "active":
		return true
	}
	return false
}

func newSandboxStopCommand() *cobra.Command {
	return newSandboxActionCommand("stop", func(cmd *cobra.Command, resolved workload.ResolvedSandbox) (any, string, string, error) {
		result, waitID, waitFor, err := sandboxJobAction[gen.AsyncOperation](cmd, resolved, "stop")
		// A stop that cancels a pending resume leaves the sandbox paused,
		// with its memory, and says so in its acceptance.
		if accepted, ok := result.(api.Raw[gen.AsyncOperation]); ok && err == nil && accepted.V.Status == "paused" {
			FromContext(cmd.Context()).Info("the stop cancelled the pending resume of sandbox %s; it stays paused with its memory and data", resolved.Detail.Id)
			waitFor = "paused"
		}
		return result, waitID, waitFor, err
	})
}

func newSandboxPauseCommand() *cobra.Command {
	return newSandboxActionCommand("pause", func(cmd *cobra.Command, resolved workload.ResolvedSandbox) (any, string, string, error) {
		return sandboxJobAction[gen.AsyncOperation](cmd, resolved, "pause")
	})
}

func newSandboxResumeCommand() *cobra.Command { return newSandboxWakeCommand("resume") }

func newSandboxRestartCommand() *cobra.Command { return newSandboxWakeCommand("restart") }

func newSandboxDeleteCommand() *cobra.Command {
	return newSandboxActionCommand("delete", func(cmd *cobra.Command, resolved workload.ResolvedSandbox) (any, string, string, error) {
		a := FromContext(cmd.Context())
		target := resolved.Detail.Name
		if target == "" {
			target = resolved.Detail.Id
		}
		if err := a.Confirm("delete", target); err != nil {
			return nil, "", "", err
		}
		return sandboxJobAction[gen.AsyncOperation](cmd, resolved, "delete")
	})
}

func sandboxActionPersistenceNote(verb string) string {
	switch verb {
	case "restart":
		return "\nA persistent Linux or Windows sandbox stops, keeping its disk, then starts again; the wait ends when it is running again after it was seen leaving running.\n" +
			"A GPU sandbox that runs in a virtual machine reboots in place instead, keeping its GPUs, address and disk; it stays running, and the wait ends once its toolbox answers again (its own setup may still be finishing for a moment).\n" +
			"Either way running processes and memory are not kept. On any other sandbox, or one that is not running or already restarting, the API answers 409 (exit code 6).\n" +
			"A suspended organization or a project at its monthly budget is refused with 402 (exit code 1).\n" +
			"A 503 (exit code 1) is a restart that could not start or, for a GPU sandbox, one still under way: check the sandbox with `sandbox get` before retrying, since a retry reboots it again.\n" +
			sandboxWakeQueueNote("restart") +
			"Create a persistent sandbox with `sandbox create --persistent`."
	case "stop", "start", "pause", "resume", "fork":
		note := "\nOnly a persistent sandbox can stop, start again, pause, resume or fork (its class decides which of these it supports); on one that is not, the API answers 409 (exit code 6).\n"
		if verb == "start" {
			note += "Start cold boots a stopped or paused sandbox from its disk, discarding saved memory and running processes; use `sandbox resume` to preserve memory and processes.\n" +
				"Start always submits a request after resolving the sandbox and confirming any Mac purchase. The API decides whether it is allowed, including conflicts for running or transitioning sandboxes (exit code 6); there is no local no-op or joining an existing start.\n"
		}
		if verb == "resume" {
			note += "Resume restores a paused sandbox's memory and processes. It only accepts a paused sandbox; use `sandbox start` for a cold boot from disk.\n"
		}
		if verb == "start" || verb == "resume" {
			note += sandboxWakeQueueNote(verb) +
				"API capacity refusals (503, or 429 except LIMIT_EXCEEDED) retry within --timeout; refused attempts and retry pauses reduce the readiness budget; --no-wait submits once.\n"
		}
		if verb == "stop" {
			note += "Stop also cancels a pending start, resume or restart: the sandbox returns to stopped (paused for a pending resume) and keeps its data.\n"
		}
		return note + "Create a persistent sandbox with `sandbox create --persistent` or `sandbox create-macos --persistent`."
	case "delete":
		return "\nDelete also cancels a queued or booting create, and deletes the sandbox and its data even while a start or resume is pending; use `sandbox stop` to cancel only the pending start."
	default:
		return ""
	}
}

// sandboxWakeQueueNote explains how a start, resume or restart waits for
// capacity.
func sandboxWakeQueueNote(verb string) string {
	rest := "stopped"
	if verb == "resume" {
		rest = "paused"
	}
	return "A " + verb + " that finds no capacity waits in the queue for up to --queue-timeout (server default one day, capped by the deployment). " +
		"If it times out there, the sandbox returns to " + rest + " with its data and the command exits 8. " +
		"`sandbox stop` cancels a pending " + verb + " and keeps the data; Ctrl-C or the end of --timeout only stops waiting (exit code 8 for --timeout), and the " + verb + " continues.\n"
}

func newSandboxActionCommand(verb string, run func(cmd *cobra.Command, resolved workload.ResolvedSandbox) (any, string, string, error)) *cobra.Command {
	cmd := &cobra.Command{
		Use:   verb + " <id>",
		Short: strings.ToUpper(verb[:1]) + verb[1:] + " a sandbox",
		Long:  strings.ToUpper(verb[:1]) + verb[1:] + " a sandbox." + sandboxActionPersistenceNote(verb) + "\nExample:\n  daytona sandbox " + verb + " <id>",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			timeout, err := workload.ParseTimeout(a.Globals.Timeout)
			if err != nil {
				return err
			}
			if verb == "delete" {
				if err := a.PreflightConfirm(verb, "sandbox "+args[0]); err != nil {
					return err
				}
			}
			home, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			cache := workload.NewCatalogCache()
			resolved, err := workload.ResolveSandbox(cmd.Context(), home, cache, args[0])
			if err != nil {
				return err
			}
			var includedRegion string
			if verb == "start" && resolved.Detail.Class == workload.ClassMacOS && !a.Mode.AssumeYes {
				includedRegion, err = includedMacRegion(cmd.Context(), resolved.Client, &resolved.Detail.RegionId)
				if err != nil {
					return err
				}
				if includedRegion == "" {
					if err := confirmMacStartPurchase(cmd, resolved); err != nil {
						return err
					}
				}
			}
			var result any
			var waitID, waitFor string
			submit := func() error {
				result, waitID, waitFor, err = run(cmd, resolved)
				return err
			}
			attempt := func() error {
				return submitWithMacInclusion(resolved.Client, includedRegion, submit)
			}
			if (verb == "start" || verb == "resume") && !a.Globals.NoWait {
				timeout, err = resolved.Client.RetryCapacity(cmd.Context(), timeout, attempt)
			} else {
				err = attempt()
			}
			if err != nil {
				return err
			}
			waitOptions := workload.SandboxWaitOptions{
				ID:      waitID,
				Target:  waitFor,
				Timeout: timeout,
				Create:  verb == "fork",
				Fork:    verb == "fork",
			}
			if accepted, ok := result.(api.Raw[gen.AsyncOperation]); ok && (verb == "start" || verb == "resume" || verb == "restart") {
				waitOptions.Wake = workload.ParseWake(verb, accepted.JSON)
			}
			if verb == "start" {
				waitOptions.AllowInitialStopped = true
			}
			if verb == "restart" {
				waitOptions.Restart = true
			}
			if verb == "pause" && resolved.Detail.Class == workload.ClassMacOS {
				waitOptions.RunningAgainFails = true
			}
			if verb == "fork" && resolved.Detail.Class == workload.ClassMacOS && waitFor == "running" {
				waitOptions.StoppedPassed = true
			}
			if a.Globals.NoWait || waitID == "" || waitFor == "" {
				return printSandboxAfterAction(cmd, resolved, result, waitID, verb)
			}
			if verb == "restart" {
				inPlace, err := restartsInPlace(result)
				if err != nil {
					return err
				}
				if inPlace {
					final, err := waitForRebootedSandbox(cmd.Context(), resolved, timeout, toolboxCommandKey(cmd), waitOptions.Wake)
					if err != nil {
						return err
					}
					return a.Printer().Object(final, sandboxDetailKV(final.V))
				}
			}
			if waitFor == "deleted" {
				detail, waitErr := workload.WaitForSandbox(cmd.Context(), resolved.Client, waitOptions)
				if waitErr != nil {
					return waitErr
				}
				return a.Printer().Object(detail, sandboxDetailKV(detail.V))
			}
			final, err := workload.WaitForSandbox(cmd.Context(), resolved.Client, waitOptions)
			if err != nil {
				if waitID != resolved.Detail.Id {
					// A fork is a new sandbox the caller has no id for yet: a
					// failed wait still names it, as for a create.
					return createWaitError(waitID, err)
				}
				return err
			}
			return a.Printer().Object(final, sandboxDetailKV(final.V))
		},
	}
	addWaitFlags(cmd)
	return cmd
}

func sandboxJobAction[T any](cmd *cobra.Command, resolved workload.ResolvedSandbox, verb string) (any, string, string, error) {
	return sandboxJobActionWithBody[T](cmd, resolved, verb, nil)
}

// sandboxJobActionWithBody posts body (nil: no body at all).
func sandboxJobActionWithBody[T any](cmd *cobra.Command, resolved workload.ResolvedSandbox, verb string, body any) (any, string, string, error) {
	method := http.MethodPost
	path := fmt.Sprintf("/sandboxes/%s/%s", url.PathEscape(resolved.Detail.Id), verb)
	waitFor := map[string]string{"start": "running", "stop": "stopped", "pause": "paused", "resume": "running", "restart": "running"}[verb]
	if verb == "delete" {
		method = http.MethodDelete
		path = fmt.Sprintf("/sandboxes/%s", url.PathEscape(resolved.Detail.Id))
		waitFor = "deleted"
	}
	var resp api.Raw[T]
	if err := resolved.Client.Do(cmd.Context(), method, path, nil, body, &resp); err != nil {
		return nil, "", "", err
	}
	return resp, resolved.Detail.Id, waitFor, nil
}

// keepNameLabel carries the sandbox's labels["name"] into a replacement label
// set that does not name it, so SDK find_by_name and label searches keep
// finding the sandbox. A set that names it must agree with the sandbox name.
func keepNameLabel(body *gen.SetSandboxLabelsRequest, detail gen.Sandbox) error {
	labels := map[string]string{}
	if body.Labels != nil {
		for k, v := range *body.Labels {
			labels[k] = v
		}
	}
	if given, ok := labels[nameLabel]; ok {
		if detail.Name != "" && given != detail.Name {
			return cerr.Usage("label %q (%s) must match the sandbox name (%s)", nameLabel, given, detail.Name)
		}
	} else if detail.Labels != nil {
		if current, ok := (*detail.Labels)[nameLabel]; ok {
			labels[nameLabel] = current
		}
	}
	body.Labels = &labels
	return nil
}

func hasLabelUpdate(cmd *cobra.Command, fileBody input.Body, flags sandboxUpdateFlags) bool {
	if cmd.Flags().Changed("label") || flags.clearLabels {
		return true
	}
	_, ok := fileBody["labels"]
	return ok
}

func buildSandboxLabelsBody(cmd *cobra.Command, fileBody input.Body, flags sandboxUpdateFlags) (gen.SetSandboxLabelsRequest, error) {
	body := input.Body{}
	if existing, ok := fileBody["labels"]; ok {
		body["labels"] = existing
	}
	if flags.clearLabels {
		empty := map[string]string{}
		body["labels"] = empty
	}
	if cmd.Flags().Changed("label") {
		labels, err := input.KV(flags.labels, "--label")
		if err != nil {
			return gen.SetSandboxLabelsRequest{}, err
		}
		body["labels"] = labels
	}
	if err := input.RejectNulls(body, "labels"); err != nil {
		return gen.SetSandboxLabelsRequest{}, err
	}
	return workload.DecodeBody[gen.SetSandboxLabelsRequest](body)
}
