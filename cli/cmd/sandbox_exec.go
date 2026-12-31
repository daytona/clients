// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	tbgen "github.com/daytona/clients/cli/gen/toolbox"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/output"
	toolboxclient "github.com/daytona/clients/cli/internal/toolbox"
	"golang.org/x/term"
)

func init() {
	Register(newSandboxCommand)
}

func newSandboxCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "sandbox",
		Short:   "Create and operate sandboxes",
		Long:    "Create sandboxes, inspect their lifecycle, and run commands inside them.",
		GroupID: GroupWorkload,
	}
	cmd.AddCommand(
		newSandboxCreateCommand(),
		newSandboxCreateFromSnapshotCommand(),
		newSandboxCreateMacosCommand(),
		newSandboxCreateWindowsCommand(),
		newSandboxCreateGpuCommand(),
		newSandboxSearchCommand(),
		newSandboxListCommand(),
		newSandboxGetCommand(),
		newSandboxWaitCommand(),
		newSandboxStartCommand(),
		newSandboxStopCommand(),
		newSandboxPauseCommand(),
		newSandboxResumeCommand(),
		newSandboxRestartCommand(),
		newSandboxForkCommand(),
		newSandboxDeleteCommand(),
		newSandboxUpdateCommand(),
		newSandboxLogsCommand(),
		newSandboxUsageCommand(),
		newSandboxExecSubcommand(),
		newSandboxSessionSubcommand(),
		newSandboxSSHSubcommand(),
		newSandboxCPSubcommand(),
		newSandboxDockerSubcommand(),
		newSandboxProcessSubcommand(),
		newSandboxPortSubcommand(),
		newSandboxAccessTokenCommand(),
		newSandboxSecretsSubcommand(),
		newSandboxNetworkPolicySubcommand(),
	)
	return cmd
}

func newSandboxExecSubcommand() *cobra.Command {
	var cwd string
	var envPairs []string
	var tty, shell, login bool
	var user, name, tag string
	var executionTimeout time.Duration
	cmd := &cobra.Command{
		Use:   "exec <sandbox-id> -- <command> [args...]",
		Short: "Run a command inside a sandbox",
		Long: "Starts a sandbox process, streams its bytes, and exits with the process exit code (127 if the command cannot start). Interrupting the CLI signals the process with INT, escalating to KILL after 1s. --timeout only limits the client wait; --execution-timeout limits remote execution.\n\n" +
			"Without --shell the words after -- are the program and its arguments, run directly with no shell. With --shell they are\n" +
			"joined with spaces into one shell command line, as session run does (nothing is quoted or escaped), and the sandbox's\n" +
			"shell (bash, else sh) runs it, so pipes, redirects, globs and $VARIABLES work; quote a word once more to keep it\n" +
			"from that shell. --login (only with --shell) runs it in a login shell, which reads the login profile first.\n\n" +
			"Examples:\n  daytona sandbox exec sbx-123 -- python -V\n  printf hi | daytona sandbox exec sbx-123 -- cat\n  daytona sandbox exec sbx-123 --tty -- bash\n" +
			"  daytona sandbox exec sbx-123 --shell -- 'ls /work | wc -l'\n  daytona sandbox exec sbx-123 --shell --login -- 'echo $PATH'",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 2 {
				return cerr.Usage("sandbox exec needs a sandbox id and a command after --")
			}
			if cmd.Flags().Changed("execution-timeout") && executionTimeout <= 0 {
				return cerr.Usage("--execution-timeout must be greater than zero")
			}
			if login && !shell {
				return cerr.Usage("--login needs --shell: it selects a login shell to run the command line, and without --shell no shell runs")
			}
			request := tbgen.CreateProcessRequest{}
			if shell {
				command, err := shellCommandLine(args[1:])
				if err != nil {
					return err
				}
				request.ShellCommand = &command
				if cmd.Flags().Changed("login") {
					request.Login = &login
				}
			} else {
				argv := args[1:]
				request.Argv = &argv
			}
			if cmd.Flags().Changed("tag") {
				if err := checkProcessTag(tag); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("name") {
				if err := checkSafeIdentifier("--name", name); err != nil {
					return err
				}
			}
			a := FromContext(cmd.Context())
			env, err := input.KV(envPairs, "--env")
			if err != nil {
				return err
			}
			timeout, err := sandboxTimeout(a)
			if err != nil {
				return err
			}
			execCtx := cmd.Context()
			cancel := func() {}
			if timeout > 0 {
				var deadlineCancel context.CancelFunc
				execCtx, deadlineCancel = context.WithTimeout(execCtx, timeout)
				cancel = deadlineCancel
			}
			defer cancel()
			toolClient, _, _, err := sandboxToolboxClient(execCtx, a, args[0], toolboxCommandKey(cmd))
			if err != nil {
				return timeoutForDeadline(execCtx, timeout, err)
			}
			if executionTimeout > 0 {
				ms := executionTimeout.Milliseconds()
				if executionTimeout%time.Millisecond != 0 {
					ms++ // a positive sub-millisecond budget must not become zero
				}
				request.TimeoutMs = &ms
			}
			if cwd != "" {
				request.Cwd = &cwd
			}
			if len(env) > 0 {
				request.Env = &env
			}
			if user != "" {
				request.User = &user
			}
			if name != "" {
				request.Name = &name
			}
			if tag != "" {
				request.Tag = &tag
			}
			var result toolboxclient.ProcessResult
			if tty {
				if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
					return cerr.Usage("--tty requires a real terminal on stdin and stdout")
				}
				result, err = toolClient.StreamTerminal(execCtx, request)
			} else {
				stdin := processStdinReader()
				request.Stdin = stdinModePtr(tbgen.Closed)
				if stdin != nil {
					request.Stdin = stdinModePtr(tbgen.Open)
				}
				result, err = toolClient.StreamProcess(execCtx, toolboxclient.StreamProcessOptions{
					Request: request, Timeout: timeout, Stdout: a.Stdout, Stderr: a.Stderr,
					Stdin: stdin, LogEncoding: "base64",
				})
			}
			if errors.Is(cmd.Context().Err(), context.Canceled) && !errors.Is(execCtx.Err(), context.DeadlineExceeded) {
				toolClient.InterruptProcess(cmd.Context(), result.Process.Id)
				return cerr.FromContext(cmd.Context())
			}
			if err != nil {
				return withProcessHint(timeoutForDeadline(execCtx, timeout, err), args[0], result.Process.Id)
			}
			return exitError(result.Exit)
		},
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory inside the sandbox")
	cmd.Flags().StringArrayVar(&envPairs, "env", nil, "environment variable to set (KEY=VALUE, repeatable); the command and everything it starts can read it, so attach HTTPS API credentials to the sandbox as project secrets")
	cmd.Flags().BoolVar(&tty, "tty", false, "run the command in a PTY sized to this terminal and attach interactively (1-65535 columns and rows; a Windows sandbox refuses more than 32767)")
	cmd.Flags().StringVar(&user, "user", "", "sandbox OS user to run the command as")
	cmd.Flags().BoolVar(&shell, "shell", false, "run the words after -- as one shell command line, joined with spaces as session run does, in the sandbox's shell (bash, else sh)")
	cmd.Flags().BoolVar(&login, "login", false, "with --shell: run the command line in a login shell")
	cmd.Flags().StringVar(&name, "name", "", "live name of the process while it runs ([A-Za-z0-9._-], 1-128 characters, not . or ..); other process commands accept it in place of the id")
	cmd.Flags().StringVar(&tag, "tag", "", "tag the process ([A-Za-z0-9._-], 1-128 characters) so 'sandbox process list --tag' finds it and 'sandbox process kill-all --tag' kills it with everything it started")
	cmd.Flags().DurationVar(&executionTimeout, "execution-timeout", 0, "server-side execution deadline (positive Go duration, rounded up to milliseconds)")
	addTimeoutFlag(cmd, defaultWaitTimeout, "how long the command may run before the CLI stops waiting (Go duration; exit 8)")
	return cmd
}

// withProcessHint names a started process on a failed run, so the caller can
// still read how the command ends. The exit code and source stay err's.
func withProcessHint(err error, sandboxID, processID string) error {
	if err == nil || processID == "" {
		return err
	}
	var tooLong *toolboxclient.ProcessLogTooLongError
	if errors.As(err, &tooLong) {
		// The process has ended: say where its log reads on from.
		return &cerr.Error{Code: cerr.ExitFailure, Err: err, Hint: processLogResumeHint(sandboxID, tooLong)}
	}
	hint := fmt.Sprintf("the command may still be running: `daytona sandbox process wait %s %s` reports its result and `daytona sandbox process logs %s %s --follow --encoding base64` its output",
		sandboxID, processID, sandboxID, processID)
	wrapped := &cerr.Error{Code: cerr.ExitCode(err), Err: err, Hint: hint}
	var inner *cerr.Error
	if errors.As(err, &inner) {
		wrapped.Source = inner.Source
		if inner.Hint != "" {
			wrapped.Hint = inner.Hint + "; " + hint
		}
	}
	return wrapped
}

// processLogResumeHint is the command that reads a log on from where a
// paged read stopped at its ceiling. A value that is not one plain word is
// single-quoted for a POSIX shell, and the hint says so.
func processLogResumeHint(sandboxID string, tooLong *toolboxclient.ProcessLogTooLongError) string {
	quoted := false
	word := func(value string) string {
		w, q := hintWord(value)
		quoted = quoted || q
		return w
	}
	command := "daytona sandbox process logs " + word(sandboxID) + " " + word(tooLong.ProcessID)
	if tooLong.Cursor != "" {
		command += " --cursor " + word(tooLong.Cursor)
	}
	if tooLong.Encoding != "" && tooLong.Encoding != "text" {
		command += " --encoding " + word(tooLong.Encoding)
	}
	hint := "read the rest a page at a time with `" + command + "`"
	if quoted {
		hint += " (values quoted for a POSIX shell)"
	}
	return hint
}

// hintWord is a value as one shell word on one line, and whether it needed
// quoting: it is single-quoted (POSIX) unless it holds only characters that
// POSIX shells, cmd.exe and PowerShell all take literally inside a word.
func hintWord(value string) (string, bool) {
	value = output.SanitizeLine(value)
	safe := value != ""
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.=/:", r)) {
			safe = false
			break
		}
	}
	if safe {
		return value, false
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'", true
}

func timeoutForDeadline(ctx context.Context, timeout time.Duration, err error) error {
	if err == nil {
		return nil
	}
	if timeout > 0 && (errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)) {
		return cerr.New(cerr.ExitTimeout, "timed out after %s waiting for the process to finish", timeout)
	}
	var detail cerr.Detailed
	if errors.As(err, &detail) && detail.ErrorCode() == "PROCESS_START_FAILED" {
		return cerr.Wrap(127, err, "%s", err.Error()).WithSource(cerr.SourceProcess)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return cerr.FromContext(ctx)
	}
	return err
}
