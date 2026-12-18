// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
)

// maxExitActionDelaySeconds is the longest delay the API takes between the
// process's exit and the action (24 hours).
const maxExitActionDelaySeconds = 86400

func newSandboxExitActionSubcommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "exit-action",
		Short: "Delete, stop or pause a sandbox when one of its processes exits",
		Long: "Arm, read and cancel a sandbox's process exit action: when the named process exits, optionally after a\n" +
			"delay, the platform deletes, stops or pauses the sandbox. It is armed with your credential, from outside the\n" +
			"sandbox, so no credential is placed inside it. A sandbox holds one process exit action at a time.",
	}
	cmd.AddCommand(newSandboxExitActionCreateCommand(), newSandboxExitActionGetCommand(), newSandboxExitActionCancelCommand())
	return cmd
}

func exitActionPath(id string) string {
	return "/sandboxes/" + url.PathEscape(id) + "/process-exit-action"
}

// exitActionKV is the human view of a process exit action; a response
// without a status breaks the contract and is an error, never printed.
func exitActionKV(raw json.RawMessage) ([][2]string, error) {
	var v gen.SandboxProcessExitAction
	if err := json.Unmarshal(raw, &v); err != nil || v.Status == "" {
		return nil, cerr.New(cerr.ExitFailure, "the process exit action response has no status")
	}
	pid, delay, created := "", "", ""
	if v.Pid != nil {
		pid = strconv.FormatInt(int64(*v.Pid), 10)
	}
	if v.DelaySeconds != nil {
		if *v.DelaySeconds < 0 || *v.DelaySeconds > math.MaxInt64/int64(time.Second) {
			return nil, cerr.New(cerr.ExitFailure, "the process exit action response has a delay_seconds out of range")
		}
		delay = (time.Duration(*v.DelaySeconds) * time.Second).String()
	}
	if v.CreatedAt != nil {
		created = v.CreatedAt.UTC().Format(time.RFC3339)
	}
	return [][2]string{
		{"status", string(v.Status)},
		{"id", formatStringPtr(v.Id)},
		{"pid", pid},
		{"action", formatPtr(v.Action)},
		{"delay", delay},
		{"created_at", created},
	}, nil
}

func formatStringPtr(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func printExitAction(cmd *cobra.Command, raw json.RawMessage) error {
	kv, err := exitActionKV(raw)
	if err != nil {
		return err
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return cerr.New(cerr.ExitFailure, "the response body is not a JSON object")
	}
	return FromContext(cmd.Context()).Printer().Object(out, kv)
}

func newSandboxExitActionCreateCommand() *cobra.Command {
	var pid int
	var action string
	delay := &secondsFlag{allowZero: true}
	cmd := &cobra.Command{
		Use:   "create <sandbox>",
		Short: "Delete, stop or pause a sandbox when a process in it exits",
		Long: "Arm a process exit action on a running sandbox: once the process --pid exits and --delay has passed, the\n" +
			"platform runs --action on the sandbox. The process is tracked by its identity, so a later process that reuses\n" +
			"the PID does not keep the action from firing. A sandbox holds one action at a time: cancel the current one\n" +
			"first. --action stop and pause need a persistent sandbox (pause: Linux, without volumes). Requires\n" +
			"write:sandboxes, and delete:sandboxes for --action delete.\n" +
			"Example (delete the sandbox once a job's process ends):\n" +
			"  daytona sandbox exit-action create <sandbox> --pid 4242 --action delete --delay 30s",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if pid < 1 || pid > math.MaxInt32 {
				return cerr.Usage("--pid must be a process ID from 1 to %d", math.MaxInt32).
					WithHint("read it with `daytona sandbox process get <sandbox> <process-id>`")
			}
			kind := gen.ProcessExitActionKind(strings.TrimSpace(action))
			if !kind.Valid() {
				return cerr.Usage("--action must be delete, stop or pause, not %q", action)
			}
			if delay.seconds > maxExitActionDelaySeconds {
				return cerr.Usage("--delay must not exceed 24h")
			}
			seconds := delay.seconds
			body := gen.CreateSandboxProcessExitActionRequest{Pid: int32(pid), Action: kind, DelaySeconds: &seconds}
			a := FromContext(cmd.Context())
			resolved, err := resolveSandboxArg(cmd.Context(), a, args[0])
			if err != nil {
				return err
			}
			var raw json.RawMessage
			if err := resolved.Client.Do(cmd.Context(), http.MethodPost, exitActionPath(resolved.Detail.Id), nil, body, &raw); err != nil {
				return err
			}
			return printExitAction(cmd, raw)
		},
	}
	cmd.Flags().IntVar(&pid, "pid", 0, "the ID of the process to watch, running in the sandbox (required)")
	cmd.Flags().StringVar(&action, "action", "", "what to do once the process exits: delete, stop or pause (required)")
	addSecondsFlag(cmd.Flags(), delay, "delay", "0s", "how long to wait after the process exits before the action runs, at most 24h")
	_ = cmd.MarkFlagRequired("pid")
	_ = cmd.MarkFlagRequired("action")
	return cmd
}

func newSandboxExitActionGetCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "get <sandbox>",
		Short: "Show a sandbox's process exit action",
		Long: "Show a sandbox's process exit action: status unset (none armed), armed (the process runs, or its delay has\n" +
			"not passed) or fired, and the id `cancel --if-match` takes. Requires read:sandboxes.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			resolved, err := resolveSandboxArg(cmd.Context(), a, args[0])
			if err != nil {
				return err
			}
			var raw json.RawMessage
			if err := resolved.Client.Do(cmd.Context(), http.MethodGet, exitActionPath(resolved.Detail.Id), nil, nil, &raw); err != nil {
				return err
			}
			return printExitAction(cmd, raw)
		},
	}
}

func newSandboxExitActionCancelCommand() *cobra.Command {
	var ifMatch string
	cmd := &cobra.Command{
		Use:   "cancel <sandbox>",
		Short: "Cancel a sandbox's process exit action before it fires",
		Long: "Cancel a sandbox's process exit action before it fires. With --if-match, only the action with that id is\n" +
			"cancelled: another one armed since is refused (412) and stays armed. Without it, the current action is read\n" +
			"and cancelled. Requires write:sandboxes, and delete:sandboxes to cancel a delete action or one with no\n" +
			"created_at (armed in a sandbox whose memory this one was restored from).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ifMatch = strings.TrimSpace(ifMatch)
			if cmd.Flags().Changed("if-match") && ifMatch == "" {
				return cerr.Usage("--if-match is empty").WithHint("pass the id printed by `get`, or omit --if-match")
			}
			a := FromContext(cmd.Context())
			resolved, err := resolveSandboxArg(cmd.Context(), a, args[0])
			if err != nil {
				return err
			}
			path := exitActionPath(resolved.Detail.Id)
			if ifMatch == "" {
				if ifMatch, err = currentExitActionID(cmd.Context(), resolved.Client, path); err != nil {
					return err
				}
			}
			if err := resolved.Client.DoWithHeaders(cmd.Context(), http.MethodDelete, path, nil, http.Header{"If-Match": {ifMatch}}, nil, nil); err != nil {
				return err
			}
			return printAck(a, "id", ifMatch, "cancelled", "Cancelled the process exit action of "+resolved.Detail.Id)
		},
	}
	cmd.Flags().StringVar(&ifMatch, "if-match", "", "the id of the action to cancel (from `get` or `create`); omitted, the current action is read and cancelled")
	return cmd
}

// currentExitActionID is the id of the armed action, read just before the
// cancel; none armed is a not-found, as the cancel itself would answer.
func currentExitActionID(ctx context.Context, client *api.Client, path string) (string, error) {
	var current gen.SandboxProcessExitAction
	if err := client.Do(ctx, http.MethodGet, path, nil, nil, &current); err != nil {
		return "", err
	}
	if current.Id == nil || *current.Id == "" {
		return "", cerr.New(cerr.ExitNotFound, "the sandbox has no process exit action")
	}
	return *current.Id, nil
}
