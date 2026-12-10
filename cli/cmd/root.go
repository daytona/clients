// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package cmd is the Cobra command tree. Root wires the global flags, the
// help groups (Workload / Management), and hands every subcommand an
// *app.App through the context.
package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/output"
)

// Help group ids.
const (
	GroupAuth       = "auth"
	GroupWorkload   = "workload"
	GroupManagement = "management"
	GroupOther      = "other"
)

type ctxKey struct{}

type loadErrKey struct{}

// annotationRunsWithoutConfig marks a diagnostic command that still runs when
// the config cannot be loaded; LoadError returns the failure.
const annotationRunsWithoutConfig = "daytona/runs-without-config"

// LoadError returns why the root could not build the App for a command
// marked with annotationRunsWithoutConfig (nil when it could).
func LoadError(ctx context.Context) error {
	err, _ := ctx.Value(loadErrKey{}).(error)
	return err
}

// FromContext returns the App the root PersistentPreRunE installed.
func FromContext(ctx context.Context) *app.App {
	a, _ := ctx.Value(ctxKey{}).(*app.App)
	return a
}

// NewRoot builds the command tree. Global flags bind to a fresh Globals per
// root so tests (and embedders) never share flag state across roots.
func NewRoot(stdout, stderr io.Writer) *cobra.Command {
	globals := &app.Globals{}
	root := &cobra.Command{
		Use:   "daytona",
		Short: "Daytona — sandboxes, images, snapshots and your organization, from the terminal",
		Long: `daytona is the command line for the Daytona platform.

At a terminal it is interactive: tables, pickers and a confirmation before
the commands --yes lists (deletes, removals, Mac purchases, plan changes).
When piped, redirected or run with --output json it is a strict tool: no
prompts, --yes required where a terminal would ask, JSON on stdout,
diagnostics on stderr, and an error is one JSON object on stderr.
Authorization is decided by the server; the CLI only presents the credential
you give it, except that commands that need a login session refuse an API key
before sending it.

Get started:
  daytona login                     browser login (or --device on a remote host)
  daytona image create py312 --ref python:3.12   import a registry image once
  daytona sandbox create --image py312
  daytona sandbox exec <id> -- python -c 'print(1)'
  daytona sandbox port expose <id> 8080 --public   a preview URL with no credential
  daytona docs --full               the whole reference in one page`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       app.Version,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if err := validateFlagRules(cmd); err != nil {
				return err
			}
			if err := checkFlagCombinations(cmd); err != nil {
				return err
			}
			if cmd.Flags().Changed("output") {
				if _, err := output.ParseFormat(globals.Output); err != nil {
					return cerr.Usage("%v", err)
				}
			}
			a, err := app.Load(commandGlobals(cmd, *globals), stdout, stderr, nil)
			if err != nil {
				if runsWithoutConfig(cmd) {
					cmd.SetContext(context.WithValue(cmd.Context(), loadErrKey{}, err))
					return nil
				}
				return err
			}
			a.Ctx = cmd.Context()
			installAuth(a)
			cmd.SetContext(context.WithValue(cmd.Context(), ctxKey{}, a))
			return refuseStaticCredential(cmd, a)
		},
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	// Cobra answers --version before any pre-run hook: no config, no network.
	root.Flags().BoolP("version", "v", false, "print the CLI version and exit")
	root.SetVersionTemplate("daytona {{.Version}} (" + runtime.GOOS + "/" + runtime.GOARCH + ")\n")
	// Unknown/malformed flags are usage errors (exit 2), like every other
	// argument mistake — each command registers only the flags its request
	// type has, so "unknown flag" is how a flag from another create surface
	// is reported.
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		e := cerr.Usage("%s", err.Error())
		if hint := renamedFlagHint(cmd, err); hint != "" {
			e = e.WithHint("%s", hint)
		} else if hint := lifecycleTimeoutHint(cmd, err); hint != "" {
			e = e.WithHint("%s", hint)
		}
		return e
	})

	pf := root.PersistentFlags()
	pf.StringVar(&globals.APIURL, "api-url", "", "API base URL, for test environments (env DAYTONA_V2_API_URL; default "+app.DefaultAPIURL+")")
	pf.StringVar(&globals.APIKey, "api-key", "", "static credential sent as-is; disables the saved login for this call (env DAYTONA_API_KEY)")
	pf.StringVar(&globals.Profile, "profile", "", "saved profile to use; it must exist (env DAYTONA_PROFILE)")
	pf.StringVar(&globals.Org, "org", "", "organization id or name for this call (env DAYTONA_ORG)")
	pf.StringVar(&globals.Project, "project", "", "project id or name for this call (env DAYTONA_PROJECT)")
	pf.StringVarP(&globals.Output, "output", "o", "", "output format: table|json|yaml (yml is an alias of yaml; default table at a terminal, json otherwise)")
	pf.BoolVarP(&globals.Yes, "yes", "y", false, "confirm the commands that ask first: every delete, remove, revoke and leave command, Mac reservation purchases (reservation create, sandbox create-macos without a reservation, a macOS sandbox start that auto-reserves), reservation renew, reservation update --auto-renew=true or --auto-renew-when-empty=true, org region proxy-token rotate with no or a zero --overlap (it ends the old token at once), billing plan set and billing automatic-top-up set; non-interactive runs (no terminal, -o json|yaml, or CI) refuse them without it. --dry-run previews and every other command, including creates that buy no Mac reservation and the other billing writes, never ask (env DAYTONA_YES=1)")
	pf.BoolVarP(&globals.Quiet, "quiet", "q", false, "suppress progress and informational output on stderr")
	pf.BoolVar(&globals.Debug, "debug", false, "log every request to stderr")

	root.AddGroup(
		&cobra.Group{ID: GroupAuth, Title: "Login and context:"},
		&cobra.Group{ID: GroupWorkload, Title: "Sandboxes and resources:"},
		&cobra.Group{ID: GroupManagement, Title: "Organization management:"},
		&cobra.Group{ID: GroupOther, Title: "Other:"},
	)
	root.SetHelpCommandGroupID(GroupOther)
	root.SetCompletionCommandGroupID(GroupOther)

	for _, reg := range registry {
		root.AddCommand(reg())
	}
	root.SetHelpCommand(newHelpCommand())
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	normalizeTree(root)
	documentLoginOnly(root)
	installCompletions(root)
	return root
}

// registry collects subcommand constructors; each family's init() appends.
var registry []func() *cobra.Command

// Register adds a family constructor.
func Register(f func() *cobra.Command) { registry = append(registry, f) }

// installAuth is set by the auth command file so app gets the profile
// credential resolver without an import cycle.
var installAuth = func(*app.App) {}

// Execute runs the tree and maps the error to an exit code.
func Execute() int {
	root := NewRoot(os.Stdout, os.Stderr)
	ctx, cancel := signalContext()
	defer cancel()
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	if code := interruptedExitCode(ctx, cerr.ExitCode(err)); code != cerr.ExitCode(err) {
		err = &cerr.Error{Code: code, Msg: "terminated", Err: err}
	}
	reportError(root, os.Stdout, os.Stderr, err)
	return cerr.ExitCode(err)
}

// reportError prints err on stderr: one JSON object
// {"error": {"exit_code", "code", "message", "source", "trace_id", "hint"}}
// when the invocation's output is machine-readable (--output json or yaml,
// or the default off a terminal), prose otherwise.
func reportError(root *cobra.Command, stdout, stderr io.Writer, err error) {
	if errorOutputIsJSON(root, stdout) {
		printErrorJSON(stderr, err)
		return
	}
	printError(stderr, err)
}

func errorOutputIsJSON(root *cobra.Command, stdout io.Writer) bool {
	flag := root.PersistentFlags().Lookup("output")
	if flag == nil {
		return false
	}
	stdoutTTY := app.WriterIsTerminal(stdout)
	format, err := app.ResolveFormat(flag.Value.String(), stdoutTTY)
	if err != nil {
		// An unknown --output value: fall back to the default for this stdout.
		return !stdoutTTY
	}
	return format != output.FormatTable
}

func printErrorJSON(w io.Writer, err error) {
	details := cerr.DetailsOf(err)
	details.Message = strings.TrimSpace(details.Message)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(struct {
		Error cerr.Details `json:"error"`
	}{details})
}

func printError(w io.Writer, err error) {
	// Error text embeds server-supplied strings (error envelopes, names);
	// sanitize so a hostile message cannot drive the user's terminal.
	var ce *cerr.Error
	if errors.As(err, &ce) {
		fmt.Fprintf(w, "error: %s\n", output.Sanitize(ce.Error()))
		if ce.Hint != "" {
			fmt.Fprintf(w, "hint: %s\n", output.Sanitize(ce.Hint))
		}
		return
	}
	fmt.Fprintf(w, "error: %s\n", output.Sanitize(err.Error()))
}
