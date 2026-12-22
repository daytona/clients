// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"errors"
	"fmt"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/daytona/clients/cli/internal/regions"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/spf13/cobra"
)

func printCreatedSandbox(cmd *cobra.Command, a *app.App, home *api.Client, retryTime time.Duration, raw api.Raw[gen.SandboxCreateOperation]) error {
	created := raw.V
	cache := workload.NewCatalogCache()
	if strings.TrimSpace(created.Id) == "" || created.Id == "." || created.Id == ".." {
		return cerr.New(cerr.ExitFailure, "invalid create response: sandbox id must be non-blank and must not be . or ..")
	}
	// The create acknowledgement carries the sandbox's access token: it is
	// never printed. Both modes print the sandbox detail, the shape `sandbox
	// get` prints: --no-wait reads it once, the default waits for running.
	if a.Globals.NoWait {
		resolved, err := workload.ResolveSandbox(cmd.Context(), home, cache, created.Id)
		if err != nil {
			// The create succeeded: print what the acknowledgement says that
			// is also a detail field (never its access token), and warn.
			// Not silenced by --quiet: a billable create succeeded and its
			// detail could not be shown.
			fmt.Fprintln(a.Stderr, output.SanitizeLine(fmt.Sprintf("warning: sandbox %s was created, but reading it failed: %v", created.Id, err)))
			return a.Printer().Object(map[string]any{"id": created.Id, "name": created.Name, "status": created.Status},
				[][2]string{{"id", created.Id}, {"name", created.Name}, {"status", created.Status}})
		}
		return a.Printer().Object(resolved.Raw, sandboxDetailKV(resolved.Detail))
	}
	timeout, err := workload.ParseTimeout(a.Globals.Timeout)
	if err != nil {
		return err
	}
	cat, err := cache.Fetch(cmd.Context(), home)
	if err != nil {
		return createdButUnreadable(created.Id, err)
	}
	client := regions.ClientFor(cmd.Context(), home, cat, created.Id)
	timeout = max(0, timeout-retryTime)
	detail, err := workload.WaitForSandbox(cmd.Context(), client, workload.SandboxWaitOptions{
		ID:      created.Id,
		Target:  "running",
		Timeout: timeout,
		Create:  true,
	})
	if err != nil {
		return createWaitError(created.Id, err)
	}
	return a.Printer().Object(detail, sandboxDetailKV(detail.V))
}

// withRetryKeyHint names the idempotency key when a create or fork may have
// reached the server without a definitive answer, so a retry can replay it.
func withRetryKeyHint(err error, key string) error {
	code := cerr.ExitCode(err)
	if key == "" || (code != cerr.ExitFailure && code != cerr.ExitTimeout && code != cerr.ExitInterrupted) {
		return err
	}
	var response *api.APIError
	if code == cerr.ExitFailure && errors.As(err, &response) && response.Status < 500 {
		return err
	}
	if strings.ContainsFunc(key, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-._:/", r))
	}) {
		key = "'" + strings.ReplaceAll(key, "'", `'"'"'`) + "'"
	}
	out := &cerr.Error{Code: code, Err: err}
	var ce *cerr.Error
	out.Hint = fmt.Sprintf("the sandbox may have been created; retry with --idempotency-key %s to get the same sandbox instead of a second one", key)
	if errors.As(err, &ce) {
		out.Source = ce.Source
		if ce.Hint != "" {
			out.Hint = ce.Hint + "; " + out.Hint
		}
	}
	return out
}

// createWaitError is the error of a create or fork's wait: a create that
// timed out (its own message and hint name the outcome) as is, anything else
// naming the sandbox the accepted create made.
func createWaitError(id string, err error) error {
	if errors.Is(err, workload.ErrCreateTimedOut) {
		return err
	}
	return createdButUnreadable(id, err)
}

// createdButUnreadable keeps the exit code and details of err but names the
// sandbox the accepted create made, so a failed read or wait never leaves the
// caller without its id.
func createdButUnreadable(id string, err error) error {
	out := &cerr.Error{Code: cerr.ExitCode(err), Msg: fmt.Sprintf("sandbox %s was created, but %v", id, err), Err: err}
	var ce *cerr.Error
	if errors.As(err, &ce) {
		out.Hint, out.Source = ce.Hint, ce.Source
	}
	if out.Hint == "" {
		out.Hint = fmt.Sprintf("check it with `daytona sandbox get %s`; delete it with `daytona sandbox delete %s`", id, id)
	}
	return out
}
