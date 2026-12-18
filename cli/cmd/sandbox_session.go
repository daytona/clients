// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	tbgen "github.com/daytona/clients/cli/gen/toolbox"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/output"
	toolboxclient "github.com/daytona/clients/cli/internal/toolbox"
)

func newSandboxSessionSubcommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "Run commands in persistent shell sessions",
		Long: "A shell session is one persistent shell in the sandbox. Its commands run one at a time, in order, and the\n" +
			"working directory, exported variables and shell functions carry over between them. The session's --cwd\n" +
			"and --env apply to every command. Sessions do not survive a sandbox stop or start.\n\n" +
			"Examples:\n" +
			"  daytona sandbox session create sbx-123 --cwd /workspace\n" +
			"  daytona sandbox session run sbx-123 <session-id> -- 'cd app && export MODE=dev'\n" +
			"  daytona sandbox session run sbx-123 <session-id> -- 'echo $MODE in $PWD'\n" +
			"  daytona sandbox session delete sbx-123 <session-id>",
	}
	cmd.AddCommand(
		newSandboxSessionCreateCommand(),
		newSandboxSessionListCommand(),
		newSandboxSessionGetCommand(),
		newSandboxSessionRunCommand(),
		newSandboxSessionStartCommand(),
		newSandboxSessionCommandsCommand(),
		newSandboxSessionDeleteCommand(),
	)
	return cmd
}

func newSandboxSessionCreateCommand() *cobra.Command {
	var cwd, shell, name, tag string
	var envPairs []string
	var login bool
	cmd := &cobra.Command{
		Use:   "create <sandbox-id>",
		Short: "Start a shell session",
		Long: "Starts one persistent shell and prints its process record; its id is the session id the other session\n" +
			"commands take (a --name works in its place while the session runs). --cwd and --env apply to every\n" +
			"command run in the session. --shell must be a POSIX shell (bash, sh, dash, zsh, ksh) on Linux and macOS.\n\n" +
			"Example:\n  daytona sandbox session create sbx-123 --cwd /workspace --env MODE=dev",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("cwd") && strings.TrimSpace(cwd) == "" {
				return cerr.Usage("--cwd must not be blank")
			}
			if cmd.Flags().Changed("shell") && strings.TrimSpace(shell) == "" {
				return cerr.Usage("--shell must not be blank")
			}
			if cmd.Flags().Changed("name") {
				if err := checkSessionIdentifier("--name", name); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("tag") {
				if err := checkSessionIdentifier("--tag", tag); err != nil {
					return err
				}
			}
			env, err := input.KV(envPairs, "--env")
			if err != nil {
				return err
			}
			a := FromContext(cmd.Context())
			toolClient, _, _, err := sandboxToolboxClient(cmd.Context(), a, args[0], toolboxCommandKey(cmd))
			if err != nil {
				return err
			}
			kind := tbgen.Session
			request := tbgen.CreateProcessRequest{Kind: &kind}
			if cwd != "" {
				request.Cwd = &cwd
			}
			if len(env) > 0 {
				request.Env = &env
			}
			if shell != "" {
				request.Shell = &shell
			}
			if cmd.Flags().Changed("login") {
				request.Login = &login
			}
			if name != "" {
				request.Name = &name
			}
			if tag != "" {
				request.Tag = &tag
			}
			session, err := toolClient.StartProcess(cmd.Context(), request)
			return printStartedProcess(a, session, err)
		},
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory of the shell, for every command in the session")
	cmd.Flags().StringArrayVar(&envPairs, "env", nil, "environment variable for every command in the session (KEY=VALUE, repeatable); those commands and everything they start can read it, so attach HTTPS API credentials to the sandbox as project secrets")
	cmd.Flags().StringVar(&shell, "shell", "", "shell to run, a path or a name (a POSIX shell on Linux and macOS; default: the sandbox's)")
	cmd.Flags().BoolVar(&login, "login", false, "start a login shell")
	cmd.Flags().StringVar(&name, "name", "", "live name of the session while it runs ([A-Za-z0-9._-], 1-128 characters, not . or ..); usable in place of its id")
	cmd.Flags().StringVar(&tag, "tag", "", "tag the session ([A-Za-z0-9._-], 1-128 characters, not . or ..); its commands carry the same tag")
	return cmd
}

func newSandboxSessionListCommand() *cobra.Command {
	var state string
	cmd := &cobra.Command{
		Use:   "list <sandbox-id>",
		Short: "List shell sessions in a sandbox",
		Long:  "Lists the sandbox's shell sessions (sandbox process list --kind session).",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			toolClient, _, _, err := sandboxToolboxClient(cmd.Context(), a, args[0], toolboxCommandKey(cmd))
			if err != nil {
				return err
			}
			query := url.Values{}
			query.Set("kind", string(tbgen.Session))
			if state != "" {
				query.Set("state", state)
			}
			items, err := toolClient.ListProcesses(cmd.Context(), query)
			if err != nil {
				return err
			}
			return printToolboxList(a, output.List[api.Raw[tbgen.ProcessDto]]{Items: items}, func(items []tbgen.ProcessDto) output.Table {
				rows := make([][]string, 0, len(items))
				for _, item := range items {
					rows = append(rows, []string{item.Id, string(item.State), derefString(item.Name), derefString(item.Tag), item.Cwd})
				}
				return output.Table{Headers: []string{"ID", "STATE", "NAME", "TAG", "CWD"}, Rows: rows}
			})
		},
	}
	addSessionStateFlag(cmd, &state)
	return cmd
}

func newSandboxSessionGetCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "get <sandbox-id> <session-id>",
		Short: "Fetch a shell session",
		Long:  "Prints the session's process record, including the shell's current working directory.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			toolClient, _, _, err := sandboxToolboxClient(cmd.Context(), a, args[0], toolboxCommandKey(cmd))
			if err != nil {
				return err
			}
			session, err := getSession(cmd.Context(), toolClient, args[1])
			if err != nil {
				return err
			}
			return printToolboxObject(a, session, processKV(session.V))
		},
	}
}

func newSandboxSessionRunCommand() *cobra.Command {
	var name string
	var executionTimeout time.Duration
	cmd := &cobra.Command{
		Use:   "run <sandbox-id> <session-id> -- <command> [args...]",
		Short: "Run a command in a shell session",
		Long: "Runs a command in the session's shell, streams its output, and exits with its exit code, like sandbox exec.\n" +
			"The words after -- are joined with spaces into one shell command (quote it to keep it as written), and\n" +
			"the command waits for any command queued ahead of it. A piped stdin is the command's input. The command runs\n" +
			"inside the session's shell, so `exit` ends the session; use `return N` to end only the command. --timeout only\n" +
			"limits the client wait; --execution-timeout stops the command (its clock starts when the command starts);\n" +
			"the session survives unless the command is still running 5s after the deadline, which ends the session.\n" +
			"Interrupting the CLI signals the command with INT, escalating to KILL after 1s;\n" +
			"the session survives.\n\n" +
			"Examples:\n" +
			"  daytona sandbox session run sbx-123 <session-id> -- 'cd /tmp && export X=1'\n" +
			"  daytona sandbox session run sbx-123 <session-id> -- echo '$X' in '$PWD'",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			request, err := sessionCommandRequest(cmd, args, name, executionTimeout)
			if err != nil {
				return err
			}
			a := FromContext(cmd.Context())
			timeout, err := sandboxTimeout(a)
			if err != nil {
				return err
			}
			runCtx := cmd.Context()
			cancel := func() {}
			if timeout > 0 {
				var deadlineCancel context.CancelFunc
				runCtx, deadlineCancel = context.WithTimeout(runCtx, timeout)
				cancel = deadlineCancel
			}
			defer cancel()
			toolClient, _, _, err := sandboxToolboxClient(runCtx, a, args[0], toolboxCommandKey(cmd))
			if err != nil {
				return timeoutForDeadline(runCtx, timeout, err)
			}
			stdin := processStdinReader()
			request.Stdin = stdinModePtr(tbgen.Closed)
			if stdin != nil {
				request.Stdin = stdinModePtr(tbgen.Open)
			}
			result, err := toolClient.StreamProcess(runCtx, toolboxclient.StreamProcessOptions{
				Request: request, Timeout: timeout, Stdout: a.Stdout, Stderr: a.Stderr,
				Stdin: stdin, LogEncoding: "base64",
			})
			if errors.Is(cmd.Context().Err(), context.Canceled) && !errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				toolClient.InterruptProcess(cmd.Context(), result.Process.Id)
				return cerr.FromContext(cmd.Context())
			}
			if err != nil {
				return withProcessHint(timeoutForDeadline(runCtx, timeout, err), args[0], result.Process.Id)
			}
			return exitError(result.Exit)
		},
	}
	addSessionCommandFlags(cmd, &name, &executionTimeout)
	addTimeoutFlag(cmd, defaultWaitTimeout, "how long the command may run before the CLI stops waiting (Go duration; exit 8); the command keeps running")
	return cmd
}

func newSandboxSessionStartCommand() *cobra.Command {
	var name string
	var executionTimeout time.Duration
	cmd := &cobra.Command{
		Use:   "start <sandbox-id> <session-id> -- <command> [args...]",
		Short: "Queue a command in a shell session without waiting",
		Long: "Queues a command in the session's shell and prints its process record without waiting for it. Read its\n" +
			"output with sandbox process logs, wait for it with sandbox process wait, and interrupt it with sandbox\n" +
			"process signal <sandbox-id> <process-id> INT (the session survives). The words after -- are joined with\n" +
			"spaces into one shell command. Its logs are kept for a while after it exits.\n\n" +
			"Example:\n  daytona sandbox session start sbx-123 <session-id> -- 'npm run build > build.log 2>&1'",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			request, err := sessionCommandRequest(cmd, args, name, executionTimeout)
			if err != nil {
				return err
			}
			a := FromContext(cmd.Context())
			toolClient, _, _, err := sandboxToolboxClient(cmd.Context(), a, args[0], toolboxCommandKey(cmd))
			if err != nil {
				return err
			}
			request.Stdin = stdinModePtr(tbgen.Closed)
			keepLogs := tbgen.KeepLogsOnExitTtl
			request.KeepLogs = &keepLogs
			process, err := toolClient.StartProcess(cmd.Context(), request)
			return printStartedProcess(a, process, err)
		},
	}
	addSessionCommandFlags(cmd, &name, &executionTimeout)
	return cmd
}

func newSandboxSessionCommandsCommand() *cobra.Command {
	var state string
	cmd := &cobra.Command{
		Use:   "commands <sandbox-id> <session-id>",
		Short: "List the commands run in a shell session",
		Long:  "Lists the commands of one session, oldest first (sandbox process list --session-id with the session's id). A command's logs are kept for a while after it exits.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			toolClient, _, _, err := sandboxToolboxClient(cmd.Context(), a, args[0], toolboxCommandKey(cmd))
			if err != nil {
				return err
			}
			// Resolve a live name to the stable id: the filter takes the id,
			// and a name is released when the session ends.
			session, err := getSession(cmd.Context(), toolClient, args[1])
			if err != nil {
				return err
			}
			query := url.Values{}
			query.Set("sessionId", session.V.Id)
			if state != "" {
				query.Set("state", state)
			}
			items, err := toolClient.ListProcesses(cmd.Context(), query)
			if err != nil {
				return err
			}
			return printToolboxList(a, output.List[api.Raw[tbgen.ProcessDto]]{Items: items}, func(items []tbgen.ProcessDto) output.Table {
				rows := make([][]string, 0, len(items))
				for _, item := range items {
					exit := ""
					if item.ExitCode != nil {
						exit = strconv.Itoa(int(*item.ExitCode))
					}
					rows = append(rows, []string{item.Id, string(item.State), exit, derefString(item.Name), derefString(item.ShellCommand)})
				}
				return output.Table{Headers: []string{"ID", "STATE", "EXIT", "NAME", "COMMAND"}, Rows: rows}
			})
		},
	}
	addSessionStateFlag(cmd, &state)
	return cmd
}

func newSandboxSessionDeleteCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <sandbox-id> <session-id>",
		Short: "End a shell session and delete it",
		Long: "Ends the session's shell, including a command still running in it, and deletes the session with every\n" +
			"command record and log. Prints {\"id\", \"deleted\": true}. A process that is not a session is refused.\n" +
			"It asks for confirmation at a terminal; off a terminal it needs --yes (or DAYTONA_YES=1).\n\n" +
			"Example:\n  daytona sandbox session delete sbx-123 <session-id> --yes",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			target := "session " + args[1] + " of sandbox " + args[0]
			if err := a.PreflightConfirm("delete", target); err != nil {
				return err
			}
			toolClient, _, _, err := sandboxToolboxClient(cmd.Context(), a, args[0], toolboxCommandKey(cmd))
			if err != nil {
				return err
			}
			session, err := getSession(cmd.Context(), toolClient, args[1])
			if err != nil {
				return err
			}
			if err := a.Confirm("delete", target); err != nil {
				return err
			}
			// Delete by the stable id: a live name can move to another
			// process once this session ends.
			if err := toolClient.DeleteProcess(cmd.Context(), session.V.Id); err != nil {
				return err
			}
			return printAck(a, "id", session.V.Id, "deleted", "")
		},
	}
}

// printStartedProcess prints the record of a process StartProcess created.
// When the CLI was interrupted after the toolbox created it, the record is
// still printed, so its id is known, and the interruption is returned.
func printStartedProcess(a *app.App, process api.Raw[tbgen.ProcessDto], err error) error {
	if process.V.Id == "" {
		if err == nil {
			return cerr.New(cerr.ExitFailure, "the toolbox answered without a process id")
		}
		return err
	}
	if printErr := printToolboxObject(a, process, processKV(process.V)); printErr != nil {
		return printErr
	}
	return err
}

// getSession reads a process by id or live name and refuses one that is not
// a shell session.
func getSession(ctx context.Context, toolClient *toolboxclient.Client, ref string) (api.Raw[tbgen.ProcessDto], error) {
	session, err := toolClient.GetProcess(ctx, ref)
	if err != nil {
		return api.Raw[tbgen.ProcessDto]{}, err
	}
	if session.V.Kind != tbgen.Session {
		return api.Raw[tbgen.ProcessDto]{}, cerr.Usage("process %s is not a shell session (kind %s)", ref, session.V.Kind).
			WithHint("list sessions with `daytona sandbox session list <sandbox-id>`")
	}
	return session, nil
}

func addSessionCommandFlags(cmd *cobra.Command, name *string, executionTimeout *time.Duration) {
	cmd.Flags().StringVar(name, "name", "", "live name of the command while it runs ([A-Za-z0-9._-], 1-128 characters, not . or ..)")
	cmd.Flags().DurationVar(executionTimeout, "execution-timeout", 0, "server-side execution deadline (positive Go duration, rounded up to milliseconds); a command still running 5s after it ends the session")
}

// sessionCommandRequest builds the create request of a command run in a
// session: the session's shell runs it, so the request carries only the
// shell command, the session and the per-command options.
func sessionCommandRequest(cmd *cobra.Command, args []string, name string, executionTimeout time.Duration) (tbgen.CreateProcessRequest, error) {
	if len(args) < 3 {
		return tbgen.CreateProcessRequest{}, cerr.Usage("%s needs a sandbox id, a session id and a command after --", cmd.CommandPath())
	}
	command, err := shellCommandLine(args[2:])
	if err != nil {
		return tbgen.CreateProcessRequest{}, err
	}
	if cmd.Flags().Changed("execution-timeout") && executionTimeout <= 0 {
		return tbgen.CreateProcessRequest{}, cerr.Usage("--execution-timeout must be greater than zero")
	}
	if cmd.Flags().Changed("name") {
		if err := checkSessionIdentifier("--name", name); err != nil {
			return tbgen.CreateProcessRequest{}, err
		}
	}
	kind := tbgen.Exec
	sessionID := args[1]
	request := tbgen.CreateProcessRequest{Kind: &kind, SessionId: &sessionID, ShellCommand: &command}
	if executionTimeout > 0 {
		ms := executionTimeout.Milliseconds()
		if executionTimeout%time.Millisecond != 0 {
			ms++ // a positive sub-millisecond budget must not become zero
		}
		request.TimeoutMs = &ms
	}
	if name != "" {
		request.Name = &name
	}
	return request, nil
}

// shellCommandLine builds the one shell command line that `session run`,
// `session start` and `sandbox exec --shell` send: the words after -- joined
// with single spaces, as given, with nothing quoted or escaped. The remote
// shell then parses that line, so a word that must stay one word or keep its
// $ and quotes has to be quoted for it as well as for the local shell.
func shellCommandLine(words []string) (string, error) {
	command := strings.Join(words, " ")
	if strings.TrimSpace(command) == "" {
		return "", cerr.Usage("the command after -- is empty")
	}
	return command, nil
}

// checkSessionIdentifier refuses a session or command name or tag the
// toolbox would refuse: [A-Za-z0-9._-], 1-128 characters, not . or ..
func checkSessionIdentifier(flag, value string) error {
	bad := value == "" || len(value) > 128 || value == "." || value == ".."
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			bad = true
			break
		}
	}
	if bad {
		return cerr.Usage("%s must be 1-128 characters of [A-Za-z0-9._-], not . or .., got %q", flag, value)
	}
	return nil
}

func addSessionStateFlag(cmd *cobra.Command, state *string) {
	cmd.Flags().StringVar(state, "state", "", "filter by running|terminal|all")
	_ = cmd.RegisterFlagCompletionFunc("state", cobra.FixedCompletions([]string{"running", "terminal", "all"}, cobra.ShellCompDirectiveNoFileComp))
}
