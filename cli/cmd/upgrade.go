// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
)

// upgradeTool is one published migration tool and the runner that starts it.
type upgradeTool struct {
	language string // the name in messages
	runner   string // npx or uvx
	pkg      string // the published package
	install  string // how to get the runner
}

var (
	upgradeTypeScript = upgradeTool{language: "TypeScript/JavaScript", runner: "npx", pkg: "@daytona/upgrade",
		install: "install Node.js 20 or newer (it provides npx), then retry"}
	upgradePython = upgradeTool{language: "Python", runner: "uvx", pkg: "daytona-upgrade",
		install: "install uv (https://docs.astral.sh/uv/), then retry"}
)

// upgradeSkippedDirectories are never searched for project files: the
// directories both migration tools skip (installed dependencies, virtual
// environments, caches, build output and .git).
var upgradeSkippedDirectories = map[string]bool{
	"node_modules": true, ".git": true, ".venv": true, "venv": true, ".tox": true, "__pycache__": true, "site-packages": true,
	"build": true, "dist": true, "out": true, "coverage": true, ".next": true, ".output": true, "storybook-static": true,
}

var (
	upgradePythonManifest = regexp.MustCompile(`^(?:pyproject\.toml|setup\.py|setup\.cfg|Pipfile|requirements.*\.txt|(?:requirements|constraints).*\.in)$`)
	// A Daytona requirement: a line that starts with one (requirements files,
	// setup.cfg), a quoted one (pyproject.toml, setup.py, Pipfile lists), or a
	// table key (Poetry, Pipfile). Free text naming Daytona is not one. A line
	// may end in CRLF, and a file may start with a byte order mark.
	upgradePythonRequirementLine = regexp.MustCompile(`(?im)^\x{FEFF}?[ \t]*daytona(?:[-_]sdk)?[ \t]*(?:\[[^\]\n]*\])?[ \t\r]*(?:[<>=!~;@#(]|$)`)
	upgradePythonRequirementText = regexp.MustCompile(`(?i)["']daytona(?:[-_]sdk)?[ \t]*(?:\[[^\]\n]*\])?[ \t]*(?:[<>=!~;@(]|["'])`)
	upgradePythonRequirementKey  = regexp.MustCompile(`(?im)^[ \t]*["']?daytona(?:[-_]sdk)?["']?[ \t]*=`)
	upgradePythonImport          = regexp.MustCompile(`(?m)^\s*(?:from|import)\s+daytona(?:_sdk)?\b`)
	// In a notebook each source line is a JSON string ("from daytona import X\n",)
	// or follows an escaped line break inside one; a tab is escaped too.
	upgradeNotebookImport = regexp.MustCompile(`(?:"|\\n)(?:[ \t]|\\t)*(?:from|import)(?:[ \t]|\\t)+daytona(?:_sdk)?\b`)
	upgradeNodePackage    = regexp.MustCompile(`["']@daytona(?:io)?/sdk(?:/[^"']*)?["']`)
	upgradeNodeSources    = map[string]bool{".ts": true, ".tsx": true, ".mts": true, ".cts": true, ".js": true, ".jsx": true,
		".mjs": true, ".cjs": true, ".vue": true, ".svelte": true, ".astro": true}
	upgradePythonSources = map[string]bool{".py": true, ".ipynb": true}
)

// upgradeReadLimit bounds how much of one file detection reads.
const upgradeReadLimit = 1 << 20

// upgradeWalkLimit bounds how many directory entries detection visits; past
// it, detection decides from what it has seen.
var upgradeWalkLimit = 100_000

// lookUpgradeRunner, runUpgradeTool and upgradeGOOS are replaced in tests.
var (
	lookUpgradeRunner = exec.LookPath
	upgradeGOOS       = runtime.GOOS
)

var runUpgradeTool = func(ctx context.Context, binary string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	c := exec.CommandContext(ctx, binary, args...)
	c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
	// An interrupt reaches the tool from the terminal; on a cancelled context
	// ask it to stop before killing it, so it can finish an atomic rename.
	if runtime.GOOS != "windows" {
		c.Cancel = func() error { return c.Process.Signal(os.Interrupt) }
		c.WaitDelay = 10 * time.Second
	}
	return c.Run()
}

func init() {
	Register(newUpgradeCommand)
}

func newUpgradeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "upgrade [path] [options...]",
		Short: "Migrate a project from SDK 0.x to SDK 2.x with the Daytona migration tool",
		Long: `Runs the Daytona migration tool that matches the project: ` + "`npx @daytona/upgrade`" + ` for
TypeScript and JavaScript, ` + "`uvx daytona-upgrade`" + ` for Python. A release CLI runs the
newest tool release of its major at or below its own version (a CLI-only
release publishes no tool of its own version); a pre-release CLI
(X.Y.Z-alpha.N) runs the newest pre-release of X.Y.Z at or below its version;
a development build runs the latest release. Every argument after ` + "`upgrade`" + ` is
passed to the tool unchanged (-h / --help print this help instead), and its
exit status is the command's.

The project is the path argument (default: the current directory). A
package.json or Python manifest (pyproject.toml, setup.py, setup.cfg, Pipfile,
requirements*.txt) that requires the Daytona SDK, or a source file or notebook
that imports it, selects its language; without one, any package.json or
JavaScript / TypeScript source selects TypeScript and any Python manifest or
source selects Python. node_modules, .git, virtual environments, caches and
build output are not searched. A project with both runs the TypeScript tool,
then the Python tool. When the SDK selected both, a refusal (exit 2) of the
first stops there, and a first run that succeeded has checked the Git tree,
so the second gets --force. After any other exit of the first (its runner may
have failed before starting it), or when no SDK reference selected the tools,
the second checks the tree itself, and so refuses changes the first left
uncommitted; without an SDK reference the first's refusal does not stop it.
With --yes, npx is also told not to ask before installing the tool. With
--json each tool prints its own report.

The tool's options (see the migration guide, upgrade/MIGRATION.md):
  --suggest-v2          write daytona-v2: suggestion comments; no code or dependency change
  --remove-suggestions  remove daytona-v2: suggestion comments
  --dry                 show the diff, write nothing (skips the Git check); the CLI
                        also prints each command it runs on stderr first
  --print               print changed files instead of writing them (skips the Git check)
  --json                print the report as JSON (with --suggest-v2, writes nothing)
  --force               run on a Git tree with uncommitted changes
  -y, --yes             do not prompt (automatic when stdin is not a terminal)
  --drop-api-url        accept API URLs the tool cannot verify, asserting they point at Daytona Cloud
  --strict              exit 1 when manual items remain
  --allow-newer-v0      migrate a project on a newer 0.x minor than SDK 2.x runs as .v0

The command needs npx (Node.js) or uvx (uv) on PATH and runs locally: it
reads no Daytona configuration or credential and sends no request to the
Daytona API. npx runs in the current directory, so the project there decides
where the tool comes from: npx downloads it from the registry npm is
configured to use, which includes a registry set in that project's .npmrc, or
runs a matching @daytona/upgrade that is already in its node_modules. uvx
downloads the tool from the package index uv is configured to use (PyPI by
default). Run the command only in a project you trust.
The CLI's global flags (--api-key, --profile, -o, ...) are refused, except
-y/--yes, which is also the tool's.`,
		Example: `  daytona upgrade --dry          preview the migration of the current directory
  daytona upgrade ./app --yes    migrate ./app without prompting
  daytona upgrade --suggest-v2   add v2 suggestion comments`,
		GroupID: GroupOther,
		Args:    cobra.ArbitraryArgs,
		// The path can follow the tool's options, so runUpgrade checks it.
		Annotations:        map[string]string{annotationFreeTextFrom: "0"},
		DisableFlagParsing: true,
		// No configuration, credential or API call: skip the root's setup.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE:              runUpgrade,
	}
}

func runUpgrade(cmd *cobra.Command, args []string) error {
	// With flag parsing off, the CLI's global flags (before or after
	// `upgrade`) arrive here; none is a tool option except --yes.
	if flag := upgradeGlobalFlag(cmd.Root(), args); flag != "" {
		return cerr.Usage("%s is a global flag of the CLI and does not apply to `daytona upgrade`", flag).
			WithHint("remove it; the migration tool reads no CLI configuration")
	}
	if upgradeWantsHelp(args) {
		return cmd.Help()
	}
	target := upgradeTarget(args)
	if strings.TrimSpace(target) == "" {
		return cerr.Usage("argument <path> is empty").WithHint("run `%s --help` for usage", cmd.CommandPath())
	}
	tools, confirmed, err := detectUpgradeTools(target)
	if err != nil {
		return err
	}
	// --dry skips the tools' Git check, so it never adds --force (below) and
	// prints the exact commands before running any.
	dry := slices.Contains(upgradeOptions(args), "--dry")
	commands := make([][]string, len(tools))
	for i, tool := range tools {
		commands[i] = upgradeToolArgs(tool, args, false)
		if dry {
			fmt.Fprintf(cmd.ErrOrStderr(), "Command: %s\n", shellJoin(append([]string{tool.runner}, commands[i]...)))
		}
	}
	runners := make([]string, len(tools))
	for i, tool := range tools {
		runner, err := lookUpgradeRunner(tool.runner)
		if err != nil {
			return cerr.Usage("%s is not installed or not on PATH; the %s migration tool needs it", tool.runner, tool.language).
				WithHint("%s", tool.install)
		}
		if err := checkUpgradeArgs(runner, commands[i]); err != nil {
			return err
		}
		runners[i] = runner
	}
	code := 0
	var last error
	var failed []upgradeTool
	for i, tool := range tools {
		command := commands[i]
		// When the SDK decided both tools and the first succeeded, it checked
		// the Git tree and may have changed it, so the second runs with
		// --force. After any other exit (the runner may have failed before
		// starting the tool, which then checked nothing), or when no SDK
		// reference decided (the first may find no Daytona code), each tool
		// checks the tree itself.
		if confirmed && i > 0 && len(failed) == 0 && !dry {
			command = upgradeToolArgs(tool, args, true)
		}
		err := upgradeExitError(cmd.Context(), tool, runUpgradeTool(cmd.Context(), runners[i], command, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()))
		if err != nil {
			failed = append(failed, tool)
		}
		if err != nil && cerr.ExitCode(err) >= code {
			code, last = cerr.ExitCode(err), err
		}
		// A refusal (exit 2) stops a run the SDK decided; without that
		// evidence it may only mean "no Daytona code in this language".
		if errors.Is(err, context.Canceled) || confirmed && cerr.ExitCode(err) == cerr.ExitUsage || cerr.ExitCode(err) >= cerr.ExitInterrupted {
			break
		}
	}
	// The error reported is the last of the highest status; its hint names
	// every tool that failed.
	var e *cerr.Error
	if len(failed) > 1 && errors.As(last, &e) && e.Hint != "" {
		e.Hint = upgradePreReleaseHint(failed...)
	}
	return last
}

// upgradeGlobalFlag returns the name of the first CLI global flag in args
// (never its value), other than --yes, which the tool shares. A tool option
// added later with the name of a CLI global flag would be refused here too.
func upgradeGlobalFlag(root *cobra.Command, args []string) string {
	flags := root.PersistentFlags()
	for _, arg := range upgradeOptions(args) {
		switch {
		case strings.HasPrefix(arg, "--"):
			name, _, _ := strings.Cut(arg[2:], "=")
			if f := flags.Lookup(name); f != nil && f.Name != "yes" {
				return "--" + f.Name
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			// A cluster such as -yq: -y is the tool's too, the rest are not.
			for _, short := range arg[1:] {
				f := flags.ShorthandLookup(string(short))
				if f == nil {
					break
				}
				if f.Name != "yes" {
					return "--" + f.Name
				}
			}
		}
	}
	return ""
}

// upgradeOptions are the arguments before a `--`.
func upgradeOptions(args []string) []string {
	if i := slices.Index(args, "--"); i >= 0 {
		return args[:i]
	}
	return args
}

func upgradeWantsHelp(args []string) bool {
	options := upgradeOptions(args)
	return slices.Contains(options, "-h") || slices.Contains(options, "--help")
}

// upgradeTarget is the project path the tool will read: its one positional
// argument (every option of the tool is a flag without a value).
func upgradeTarget(args []string) string {
	for i, arg := range args {
		if arg == "--" {
			if i+1 < len(args) {
				return args[i+1]
			}
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			return arg
		}
	}
	return "."
}

// upgradeToolArgs is the runner's argument list: the runner's own options,
// the tool, then the caller's arguments unchanged (with --force added when
// force is set and the caller did not pass it).
//
// A stable release CLI (X.Y.Z) runs the newest tool release of its major at
// or below its own version: the tool is published with the SDKs, so a
// CLI-only release has no tool of its version. A pre-release CLI
// (X.Y.Z-alpha.N) runs the newest pre-release of X.Y.Z at or below its own
// version: npm and uv prefer a stable release over a pre-release a wider range
// allows, so the range starts at X.Y.Z's first pre-release. A development
// build runs the latest release.
func upgradeToolArgs(tool upgradeTool, args []string, force bool) []string {
	tail := args
	if force && !slices.Contains(upgradeOptions(args), "--force") {
		tail = append([]string{"--force"}, args...)
	}
	var runner []string
	if tool.runner == "npx" && upgradeYes(args) {
		// The caller's --yes also answers npx's own install prompt.
		runner = []string{"--yes"}
	}
	v, major, pre, ok := upgradeCLIVersion()
	if !ok {
		return slices.Concat(runner, []string{tool.pkg}, tail)
	}
	core, _, _ := strings.Cut(v, "-")
	if tool.runner == "uvx" {
		// uv reads a pre-release such as 2.3.0-alpha.4 as 2.3.0a4.
		floor := fmt.Sprintf("%d.0.0", major)
		if pre {
			floor = core + "a0"
		}
		return slices.Concat(runner, []string{"--from", fmt.Sprintf("%s>=%s,<=%s", tool.pkg, floor, v), tool.pkg}, tail)
	}
	// A hyphen range (>=floor <=v) has no character cmd.exe interprets, for npx.cmd.
	floor := fmt.Sprintf("%d.0.0-0", major)
	if pre {
		floor = core + "-0"
	}
	return slices.Concat(runner, []string{fmt.Sprintf("%s@%s - %s", tool.pkg, floor, v)}, tail)
}

// upgradeReleaseLabel is the pre-release label of a published release
// (scripts/release-channel.sh allows no other).
var upgradeReleaseLabel = regexp.MustCompile(`^(?:alpha|rc)\.[0-9]+$`)

// upgradeCLIVersion is the CLI version the tool's version range ends at,
// without build metadata, and whether it is a pre-release. ok is false for a
// development build and for a version no release can have (another
// pre-release label), which run the latest tool.
func upgradeCLIVersion() (version string, major int, pre, ok bool) {
	v := strings.TrimPrefix(strings.TrimSpace(app.Version), "v")
	if isUnknownVersion(v) {
		return "", 0, false, false
	}
	v, _, _ = strings.Cut(v, "+")
	major, _, ok = parseMajorMinor(v)
	if !ok || major == 0 {
		return "", 0, false, false
	}
	_, label, pre := strings.Cut(v, "-")
	if pre && !upgradeReleaseLabel.MatchString(label) {
		return "", 0, false, false
	}
	return v, major, pre, true
}

// upgradeYes reports whether the caller passed the tool's -y / --yes, spelled
// exactly: another short option that contains a y does not change npx.
func upgradeYes(args []string) bool {
	for _, arg := range upgradeOptions(args) {
		if arg == "-y" || arg == "--yes" {
			return true
		}
	}
	return false
}

// checkUpgradeArgs refuses arguments a Windows batch-file runner (npx.cmd)
// would hand to cmd.exe to interpret.
func checkUpgradeArgs(runner string, args []string) error {
	if upgradeGOOS != "windows" {
		return nil
	}
	ext := strings.ToLower(filepath.Ext(runner))
	if ext != ".cmd" && ext != ".bat" {
		return nil
	}
	for _, arg := range args {
		if strings.ContainsAny(arg, "&|<>^%!\"\r\n") {
			return cerr.Usage("argument %q has a character cmd.exe interprets; %s cannot pass it safely", arg, filepath.Base(runner))
		}
	}
	return nil
}

// detectUpgradeTools picks the migration tools for the project at path, and
// reports whether a reference to the Daytona SDK decided them (else any
// project file did).
func detectUpgradeTools(path string) ([]upgradeTool, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, cerr.Usage("path does not exist: %s", path)
		}
		return nil, false, cerr.Usage("cannot read %s: %v", path, err)
	}
	if !info.IsDir() {
		switch ext := strings.ToLower(filepath.Ext(path)); {
		case upgradePythonSources[ext]:
			return []upgradeTool{upgradePython}, true, nil
		case upgradeNodeSources[ext]:
			return []upgradeTool{upgradeTypeScript}, true, nil
		default:
			return nil, false, cerr.Usage("%s is not a Python or TypeScript/JavaScript source file", path)
		}
	}
	// A symlinked project directory is walked at its target.
	root := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		root = resolved
	}
	var node, python, nodeSDK, pythonSDK bool
	visited := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if visited++; visited > upgradeWalkLimit {
			return fs.SkipAll
		}
		if err != nil {
			if p == root {
				return err
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && upgradeSkippedDirectories[name] {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		switch {
		case name == "package.json":
			node = true
			nodeSDK = nodeSDK || upgradeFileMatches(p, upgradeNodePackage)
		case upgradeNodeSources[ext]:
			node = true
			nodeSDK = nodeSDK || upgradeFileMatches(p, upgradeNodePackage)
		case upgradePythonManifest.MatchString(name):
			python = true
			if strings.HasPrefix(name, "requirements") || strings.HasPrefix(name, "constraints") {
				pythonSDK = pythonSDK || upgradeFileMatches(p, upgradePythonRequirementLine)
			} else {
				pythonSDK = pythonSDK || upgradeFileMatches(p, upgradePythonRequirementText, upgradePythonRequirementKey, upgradePythonRequirementLine)
			}
		case ext == ".ipynb":
			python = true
			pythonSDK = pythonSDK || upgradeFileMatches(p, upgradeNotebookImport)
		case upgradePythonSources[ext]:
			python = true
			pythonSDK = pythonSDK || upgradeFileMatches(p, upgradePythonImport)
		}
		if nodeSDK && pythonSDK {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, false, cerr.Usage("cannot read %s: %v", path, err)
	}
	confirmed := nodeSDK || pythonSDK
	if confirmed {
		node, python = nodeSDK, pythonSDK
	}
	var tools []upgradeTool
	if node {
		tools = append(tools, upgradeTypeScript)
	}
	if python {
		tools = append(tools, upgradePython)
	}
	if len(tools) == 0 {
		return nil, false, cerr.Usage("found no Python or TypeScript/JavaScript project in %s", path).
			WithHint("pass the project directory: daytona upgrade <path>")
	}
	return tools, confirmed, nil
}

func upgradeFileMatches(path string, patterns ...*regexp.Regexp) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, upgradeReadLimit))
	return err == nil && slices.ContainsFunc(patterns, func(pattern *regexp.Regexp) bool { return pattern.Match(data) })
}

func upgradeExitError(ctx context.Context, tool upgradeTool, err error) error {
	if err == nil {
		return nil
	}
	if ctxErr := cerr.FromContext(ctx); ctxErr != nil {
		return ctxErr
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return cerr.Wrap(cerr.ExitFailure, err, "run %s: %v", tool.runner, err)
	}
	code := exitErr.ExitCode()
	if code < 0 {
		code = cerr.ExitFailure
		if status, ok := exitErr.Sys().(interface{ Signal() syscall.Signal }); ok && status.Signal() > 0 {
			code = 128 + int(status.Signal())
		}
		return cerr.New(code, "the %s migration tool was terminated by a signal", tool.language).WithSource(cerr.SourceUpgrade)
	}
	e := cerr.New(code, "the %s migration tool exited with code %d", tool.language, code).WithSource(cerr.SourceUpgrade)
	if hint := upgradePreReleaseHint(tool); hint != "" {
		e = e.WithHint("%s", hint)
	}
	return e
}

// upgradePreReleaseHint names the latest-release command of each tool that
// failed, for a pre-release CLI whose tool release may not be published.
func upgradePreReleaseHint(failed ...upgradeTool) string {
	if _, _, pre, ok := upgradeCLIVersion(); !pre || !ok {
		return ""
	}
	runners := make([]string, len(failed))
	commands := make([]string, len(failed))
	for i, tool := range failed {
		runners[i], commands[i] = tool.runner, fmt.Sprintf("`%s %s`", tool.runner, tool.pkg)
	}
	return fmt.Sprintf("this pre-release CLI runs a pre-release of the tool of its own version; if %s found none, run %s for the latest release",
		strings.Join(runners, " or "), strings.Join(commands, " or "))
}

// shellJoin renders args as one POSIX shell command line.
func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		if arg != "" && !strings.ContainsFunc(arg, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%+=:,./_-", r))
		}) {
			quoted[i] = arg
			continue
		}
		quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}
