// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
)

type upgradeCall struct {
	binary string
	args   []string
}

// fakeUpgradeRunners stubs PATH lookup and the tool run; exits gives each
// call's exit status in order (missing entries exit 0).
func fakeUpgradeRunners(t *testing.T, available map[string]bool, exits ...int) *[]upgradeCall {
	t.Helper()
	calls := &[]upgradeCall{}
	lookup, runTool := lookUpgradeRunner, runUpgradeTool
	t.Cleanup(func() { lookUpgradeRunner, runUpgradeTool = lookup, runTool })
	lookUpgradeRunner = func(name string) (string, error) {
		if !available[name] {
			return "", exec.ErrNotFound
		}
		return "/fake/bin/" + name, nil
	}
	runUpgradeTool = func(_ context.Context, binary string, args []string, _ io.Reader, stdout, _ io.Writer) error {
		*calls = append(*calls, upgradeCall{binary: binary, args: append([]string(nil), args...)})
		_, _ = io.WriteString(stdout, "tool output\n")
		if n := len(*calls) - 1; n < len(exits) && exits[n] != 0 {
			// `sh -c 'exit N'` yields a real *exec.ExitError carrying N.
			return exec.Command("sh", "-c", "exit "+strconv.Itoa(exits[n])).Run()
		}
		return nil
	}
	return calls
}

func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
	}
	return root
}

func setVersion(t *testing.T, version string) {
	t.Helper()
	previous := app.Version
	app.Version = version
	t.Cleanup(func() { app.Version = previous })
}

func TestUpgradeDetectsTheProjectLanguage(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"package.json naming the SDK", map[string]string{"package.json": `{"dependencies":{"@daytonaio/sdk":"0.224.0"}}`}, []string{"npx"}},
		{"source importing the new package", map[string]string{"src/app.vue": "<script>import { Daytona } from '@daytona/sdk'</script>"}, []string{"npx"}},
		{"pyproject naming the SDK", map[string]string{"pyproject.toml": "[project]\ndependencies = [\"daytona-sdk>=0.20\"]\n"}, []string{"uvx"}},
		{"requirements extra", map[string]string{"requirements-dev.txt": "daytona[v0-sdk]>=2\n"}, []string{"uvx"}},
		{"Python import", map[string]string{"main.py": "from daytona import Daytona\n"}, []string{"uvx"}},
		{"both languages", map[string]string{
			"web/package.json":   `{"dependencies":{"@daytona/sdk":"^2.0.0"}}`,
			"api/pyproject.toml": "[project]\ndependencies = [\"daytona\"]\n",
		}, []string{"npx", "uvx"}},
		{"the SDK decides over a stray script", map[string]string{
			"package.json": `{"dependencies":{"@daytonaio/sdk":"0.224.0"}}`, "scripts/tool.py": "print(1)\n",
		}, []string{"npx"}},
		{"no SDK: any Node project", map[string]string{"package.json": `{"name":"app"}`}, []string{"npx"}},
		{"no SDK: any Python project", map[string]string{"setup.cfg": "[metadata]\nname = app\n"}, []string{"uvx"}},
		{"installed, virtual-environment and .git directories are not searched", map[string]string{
			"main.py": "from daytona import Daytona\n",
			"node_modules/@daytonaio/sdk/package.json": `{"name":"@daytonaio/sdk"}`,
			".venv/lib/x.js":  "import '@daytona/sdk'",
			".git/hooks/x.js": "import '@daytona/sdk'",
		}, []string{"uvx"}},
		{"other dot directories are searched, as the tools do", map[string]string{
			"main.py": "print(1)\n", ".github/scripts/release.ts": "import { Daytona } from '@daytona/sdk'",
		}, []string{"npx"}},
		{"a notebook importing the SDK", map[string]string{
			"package.json":  `{"dependencies":{"@daytonaio/sdk":"0.224.0"}}`,
			"explore.ipynb": `{"cells":[{"cell_type":"code","source":["import os\n","from daytona import Daytona\n"]}]}`,
		}, []string{"npx", "uvx"}},
		{"a notebook with a one-string source", map[string]string{
			"explore.ipynb": `{"cells":[{"cell_type":"code","source":"x = 1\nimport daytona_sdk"}]}`, "package.json": `{"name":"app"}`,
		}, []string{"uvx"}},
		{"free text naming Daytona is no requirement", map[string]string{
			"web/package.json":       `{"dependencies":{"@daytonaio/sdk":"0.224.0"}}`,
			"tools/pyproject.toml":   "[project]\nname = \"daytona-tools\"\ndescription = \"Release scripts for the Daytona demo\"\ndependencies = [\"requests\"]\n# uses daytona\n",
			"tools/requirements.txt": "# Daytona helpers\nrequests\n",
			"tools/setup.cfg":        "[metadata]\nsummary = Daytona scripts\n",
		}, []string{"npx"}},
		{"requirement forms", map[string]string{"Pipfile": "[packages]\ndaytona = \"*\"\n"}, []string{"uvx"}},
		{"Poetry table key", map[string]string{"pyproject.toml": "[tool.poetry.dependencies]\ndaytona_sdk = \"^0.20\"\n"}, []string{"uvx"}},
		{"setup.cfg install_requires", map[string]string{"setup.cfg": "[options]\ninstall_requires =\n    daytona-sdk>=0.20\n", "package.json": `{"name":"x"}`}, []string{"uvx"}},
		{"setup.py list", map[string]string{"setup.py": "setup(install_requires=['Daytona >=0.20'])\n", "package.json": `{"name":"x"}`}, []string{"uvx"}},
		{"CRLF requirement lines", map[string]string{
			"requirements.txt": "requests\r\ndaytona\r\n", "package.json": `{"name":"x"}`,
		}, []string{"uvx"}},
		{"CRLF setup.cfg install_requires", map[string]string{
			"setup.cfg": "[options]\r\ninstall_requires =\r\n    daytona\r\n", "package.json": `{"name":"x"}`,
		}, []string{"uvx"}},
		{"a byte order mark before the first requirement", map[string]string{
			"requirements.txt": "\ufeffdaytona\n", "package.json": `{"name":"x"}`,
		}, []string{"uvx"}},
		{"a parenthesised version line", map[string]string{"requirements.txt": "daytona (>=0.20)\n", "package.json": `{"name":"x"}`}, []string{"uvx"}},
		{"a quoted parenthesised version", map[string]string{"setup.py": "setup(install_requires=['daytona (>=0.20)'])\n", "package.json": `{"name":"x"}`}, []string{"uvx"}},
		{"a tab-indented notebook import", map[string]string{
			"explore.ipynb": `{"cells":[{"cell_type":"code","source":["if True:\n","\tfrom daytona import Daytona\n"]}]}`, "package.json": `{"name":"app"}`,
		}, []string{"uvx"}},
		{"an unrelated package name does not match", map[string]string{
			"requirements.txt": "daytona-upgrade\n", "package.json": `{"dependencies":{"@daytona/sdk":"^2"}}`,
		}, []string{"npx"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tools, _, err := detectUpgradeTools(writeProject(t, tc.files))
			require.NoError(t, err)
			var runners []string
			for _, tool := range tools {
				runners = append(runners, tool.runner)
			}
			require.Equal(t, tc.want, runners)
		})
	}
}

func TestUpgradeDetectsASingleFileByExtension(t *testing.T) {
	root := writeProject(t, map[string]string{"main.py": "", "app.ts": "", "notes.txt": ""})
	tools, _, err := detectUpgradeTools(filepath.Join(root, "main.py"))
	require.NoError(t, err)
	require.Equal(t, []upgradeTool{upgradePython}, tools)
	tools, _, err = detectUpgradeTools(filepath.Join(root, "app.ts"))
	require.NoError(t, err)
	require.Equal(t, []upgradeTool{upgradeTypeScript}, tools)
	_, _, err = detectUpgradeTools(filepath.Join(root, "notes.txt"))
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
}

func TestUpgradeForwardsEveryArgumentUnchanged(t *testing.T) {
	setVersion(t, "2.3.0")
	root := writeProject(t, map[string]string{"package.json": `{"dependencies":{"@daytonaio/sdk":"0.224.0"}}`})
	calls := fakeUpgradeRunners(t, map[string]bool{"npx": true})

	stdout, stderr, code := run(t, cfgDir(t), nil, "upgrade", root, "--suggest-v2", "--json", "-y", "--strict", "--future-flag")

	require.Equal(t, 0, code, stderr)
	require.Equal(t, "tool output\n", stdout)
	require.Empty(t, stderr)
	require.Equal(t, []upgradeCall{{binary: "/fake/bin/npx",
		args: []string{"--yes", "@daytona/upgrade@2.0.0-0 - 2.3.0", root, "--suggest-v2", "--json", "-y", "--strict", "--future-flag"}}}, *calls)
}

func TestUpgradeRunsTheToolOfTheCurrentDirectoryByDefault(t *testing.T) {
	setVersion(t, "2.0.0-alpha.9")
	root := writeProject(t, map[string]string{"pyproject.toml": "[project]\ndependencies = [\"daytona_sdk\"]\n"})
	t.Chdir(root)
	calls := fakeUpgradeRunners(t, map[string]bool{"uvx": true})

	_, stderr, code := run(t, cfgDir(t), nil, "upgrade", "--yes")

	require.Equal(t, 0, code, stderr)
	require.Equal(t, []upgradeCall{{binary: "/fake/bin/uvx", args: []string{"--from", "daytona-upgrade>=2.0.0a0,<=2.0.0-alpha.9", "daytona-upgrade", "--yes"}}}, *calls)
}

func TestUpgradeRunsTheLatestToolFromADevelopmentBuild(t *testing.T) {
	setVersion(t, "0.0.0-dev")
	root := writeProject(t, map[string]string{"main.py": "import daytona\n"})
	calls := fakeUpgradeRunners(t, map[string]bool{"uvx": true})

	_, stderr, code := run(t, cfgDir(t), nil, "upgrade", "--", root)

	require.Equal(t, 0, code, stderr)
	require.Equal(t, []upgradeCall{{binary: "/fake/bin/uvx", args: []string{"daytona-upgrade", "--", root}}}, *calls)
}

func TestUpgradeDryPrintsEachCommandBeforeRunning(t *testing.T) {
	setVersion(t, "2.3.0")
	root := writeProject(t, map[string]string{
		"package.json":   `{"dependencies":{"@daytona/sdk":"^2"}}`,
		"pyproject.toml": "[project]\ndependencies = [\"daytona\"]\n",
	})
	calls := fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true})

	_, stderr, code := run(t, cfgDir(t), nil, "upgrade", root, "--dry")

	require.Equal(t, 0, code, stderr)
	require.Equal(t, "Command: npx '@daytona/upgrade@2.0.0-0 - 2.3.0' "+shellJoin([]string{root})+" --dry\n"+
		"Command: uvx --from 'daytona-upgrade>=2.0.0,<=2.3.0' daytona-upgrade "+shellJoin([]string{root})+" --dry\n", stderr)
	// --dry skips the Git check, so the second run needs no --force.
	require.Equal(t, []upgradeCall{
		{binary: "/fake/bin/npx", args: []string{"@daytona/upgrade@2.0.0-0 - 2.3.0", root, "--dry"}},
		{binary: "/fake/bin/uvx", args: []string{"--from", "daytona-upgrade>=2.0.0,<=2.3.0", "daytona-upgrade", root, "--dry"}},
	}, *calls)
}

func TestUpgradeMixedProjectKeepsTheCallersForceAndStopsOnARefusal(t *testing.T) {
	setVersion(t, "2.3.0")
	root := writeProject(t, map[string]string{
		"package.json": `{"dependencies":{"@daytona/sdk":"^2"}}`, "requirements.txt": "daytona\n",
	})

	calls := fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true})
	_, stderr, code := run(t, cfgDir(t), nil, "upgrade", root, "--force")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, []string{"--from", "daytona-upgrade>=2.0.0,<=2.3.0", "daytona-upgrade", root, "--force"}, (*calls)[1].args)

	calls = fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true}, 2)
	_, stderr, code = run(t, cfgDir(t), nil, "upgrade", root)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "the TypeScript/JavaScript migration tool exited with code 2")
	require.Len(t, *calls, 1)
}

func TestUpgradePassesTheHighestExitStatusThrough(t *testing.T) {
	root := writeProject(t, map[string]string{
		"package.json": `{"dependencies":{"@daytona/sdk":"^2"}}`, "requirements.txt": "daytona\n",
	})
	calls := fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true}, 1, 0)

	stdout, stderr, code := run(t, cfgDir(t), nil, "upgrade", root, "--strict")

	require.Equal(t, 1, code)
	require.Len(t, *calls, 2)
	require.Equal(t, "tool output\ntool output\n", stdout)
	var exitErr *cerr.Error
	err := upgradeExitError(context.Background(), upgradeTypeScript, exec.Command("sh", "-c", "exit 1").Run())
	require.True(t, errors.As(err, &exitErr))
	require.Equal(t, cerr.SourceUpgrade, cerr.DetailsOf(err).Source)
	require.Contains(t, stderr, "exited with code 1")
}

func TestUpgradeRefusesWhenTheRunnerIsMissing(t *testing.T) {
	root := writeProject(t, map[string]string{"package.json": `{"dependencies":{"@daytona/sdk":"^2"}}`})
	calls := fakeUpgradeRunners(t, map[string]bool{"uvx": true})

	_, stderr, code := run(t, cfgDir(t), nil, "upgrade", root, "--dry")

	require.Equal(t, cerr.ExitUsage, code)
	require.Contains(t, stderr, "Command: npx @daytona/upgrade")
	require.Contains(t, stderr, "npx is not installed or not on PATH")
	require.Contains(t, stderr, "Node.js")
	require.Empty(t, *calls)
}

func TestUpgradeRefusesAProjectItCannotRecognize(t *testing.T) {
	calls := fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true})

	_, stderr, code := run(t, cfgDir(t), nil, "upgrade", writeProject(t, map[string]string{"README.md": "x"}))
	require.Equal(t, cerr.ExitUsage, code)
	require.Contains(t, stderr, "found no Python or TypeScript/JavaScript project")

	_, stderr, code = run(t, cfgDir(t), nil, "upgrade", filepath.Join(t.TempDir(), "missing"))
	require.Equal(t, cerr.ExitUsage, code)
	require.Contains(t, stderr, "path does not exist")

	for _, args := range [][]string{{"upgrade", ""}, {"upgrade", "--dry", " "}, {"upgrade", "--", ""}} {
		_, stderr, code = run(t, cfgDir(t), nil, args...)
		require.Equal(t, cerr.ExitUsage, code, args)
		require.Contains(t, stderr, "argument <path> is empty", args)
	}
	require.Empty(t, *calls)
}

func TestUpgradeHelpRunsNothing(t *testing.T) {
	calls := fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true})
	for _, args := range [][]string{{"upgrade", "--help"}, {"upgrade", ".", "-h"}, {"help", "upgrade"}} {
		stdout, _, code := run(t, cfgDir(t), nil, args...)
		require.Equal(t, 0, code)
		require.Contains(t, stdout, "--suggest-v2")
		require.Contains(t, stdout, "daytona upgrade [path] [options...]")
	}
	require.Empty(t, *calls)
}

// The command reads no configuration: a config file that fails to load
// stops every API command, not this one.
func TestUpgradeIgnoresTheCLIConfiguration(t *testing.T) {
	dir := cfgDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("{{not yaml"), 0o600))
	root := writeProject(t, map[string]string{"main.py": "import daytona\n"})
	calls := fakeUpgradeRunners(t, map[string]bool{"uvx": true})

	env := map[string]string{"DAYTONA_PROFILE": "missing"}
	_, stderr, code := run(t, dir, env, "upgrade", root)

	require.Equal(t, 0, code, stderr)
	require.Len(t, *calls, 1)
	_, _, code = run(t, dir, env, "org", "list")
	require.NotEqual(t, 0, code)
}

func TestShellJoinQuotesOnlyWhatNeedsIt(t *testing.T) {
	require.Equal(t, `npx @daytona/upgrade@2.3.0 ./app --dry 'my dir' 'it'\''s' ''`,
		shellJoin([]string{"npx", "@daytona/upgrade@2.3.0", "./app", "--dry", "my dir", "it's", ""}))
}

// A CLI-only release publishes no tool of its version: each runner resolves
// the newest tool release of the CLI's major at or below it.
func TestUpgradeRunsTheNewestToolAtOrBelowTheCLIVersion(t *testing.T) {
	for _, tc := range []struct{ version, npm, uv string }{
		{"2.3.1", "@daytona/upgrade@2.0.0-0 - 2.3.1", "daytona-upgrade>=2.0.0,<=2.3.1"},
		{"v3.0.2", "@daytona/upgrade@3.0.0-0 - 3.0.2", "daytona-upgrade>=3.0.0,<=3.0.2"},
		// A pre-release CLI: npm and uv pick a stable release over a pre-release
		// whenever the range allows one, so the range holds only X.Y.Z's
		// pre-releases (a resolved 2.6.0-alpha.2 rather than a stable 2.5.0).
		{"2.6.0-alpha.2", "@daytona/upgrade@2.6.0-0 - 2.6.0-alpha.2", "daytona-upgrade>=2.6.0a0,<=2.6.0-alpha.2"},
		{"3.0.0-rc.1", "@daytona/upgrade@3.0.0-0 - 3.0.0-rc.1", "daytona-upgrade>=3.0.0a0,<=3.0.0-rc.1"},
	} {
		setVersion(t, tc.version)
		require.Equal(t, []string{tc.npm, "."}, upgradeToolArgs(upgradeTypeScript, []string{"."}, false), tc.version)
		require.Equal(t, []string{"--from", tc.uv, "daytona-upgrade", "."}, upgradeToolArgs(upgradePython, []string{"."}, false), tc.version)
	}
	// Build metadata is not part of the bound (uv refuses it there).
	setVersion(t, "2.6.0-alpha.2+abc")
	require.Equal(t, []string{"@daytona/upgrade@2.6.0-0 - 2.6.0-alpha.2", "."}, upgradeToolArgs(upgradeTypeScript, []string{"."}, false))
	require.Equal(t, []string{"--from", "daytona-upgrade>=2.6.0a0,<=2.6.0-alpha.2", "daytona-upgrade", "."}, upgradeToolArgs(upgradePython, []string{"."}, false))
	// A pre-release label no release has (a local build) runs the latest tool.
	for _, version := range []string{"0.0.0-dev", "unknown", "0.1.0", "2.6.0-dev.3", "2.6.0-beta.1"} {
		setVersion(t, version)
		require.Equal(t, []string{"@daytona/upgrade", "."}, upgradeToolArgs(upgradeTypeScript, []string{"."}, false), version)
		require.Equal(t, []string{"daytona-upgrade", "."}, upgradeToolArgs(upgradePython, []string{"."}, false), version)
	}
}

// Global flags reach the command with flag parsing off, wherever they are;
// they are refused by name, and a credential value is never echoed or run.
func TestUpgradeRefusesGlobalFlagsWithoutEchoingTheirValues(t *testing.T) {
	root := writeProject(t, map[string]string{"main.py": "import daytona\n"})
	calls := fakeUpgradeRunners(t, map[string]bool{"uvx": true})
	for _, tc := range []struct {
		args []string
		flag string
	}{
		{[]string{"--api-key=dtn_SECRETVALUE", "upgrade", "--dry", root}, "--api-key"},
		{[]string{"--api-key", "dtn_SECRETVALUE", "upgrade", root}, "--api-key"},
		{[]string{"-o", "json", "upgrade", root}, "--output"},
		{[]string{"upgrade", root, "-ojson"}, "--output"},
		{[]string{"--profile", "prod", "upgrade", root}, "--profile"},
		{[]string{"upgrade", "--debug", root}, "--debug"},
		{[]string{"upgrade", "-yq", root}, "--quiet"},
	} {
		stdout, stderr, code := run(t, cfgDir(t), nil, tc.args...)
		require.Equal(t, cerr.ExitUsage, code, tc.args)
		require.Contains(t, stderr, tc.flag+" is a global flag of the CLI and does not apply to `daytona upgrade`", tc.args)
		require.NotContains(t, stdout+stderr, "dtn_SECRETVALUE", tc.args)
	}
	require.Empty(t, *calls)

	// --yes is the tool's option too; after `--` everything is the tool's.
	for _, args := range [][]string{{"--yes", "upgrade", root}, {"upgrade", "-y", root}, {"upgrade", root, "--", "--debug"}} {
		_, stderr, code := run(t, cfgDir(t), nil, args...)
		require.Equal(t, 0, code, stderr)
	}
	require.Len(t, *calls, 3)
}

func TestUpgradeRefusesCmdMetacharactersForABatchRunnerOnWindows(t *testing.T) {
	goos := upgradeGOOS
	t.Cleanup(func() { upgradeGOOS = goos })
	upgradeGOOS = "windows"
	require.NoError(t, checkUpgradeArgs(`C:\node\npx.cmd`, []string{"@daytona/upgrade@2.0.0-0 - 2.3.0", `C:\my app`, "--dry"}))
	require.NoError(t, checkUpgradeArgs(`C:\uv\uvx.exe`, []string{"--from", "daytona-upgrade>=2.0.0,<=2.3.0", "a&b"}))
	for _, arg := range []string{"a&b", "a|b", "<x", "%PATH%", "x!", `"`, "a\nb"} {
		err := checkUpgradeArgs(`C:\node\npx.cmd`, []string{arg})
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), arg)
	}
	upgradeGOOS = "linux"
	require.NoError(t, checkUpgradeArgs("/usr/bin/npx", []string{"a&b"}))
}

func TestUpgradeDetectsASymlinkedProjectDirectory(t *testing.T) {
	root := writeProject(t, map[string]string{"app/package.json": `{"dependencies":{"@daytona/sdk":"^2"}}`})
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(filepath.Join(root, "app"), link))
	tools, confirmed, err := detectUpgradeTools(link)
	require.NoError(t, err)
	require.True(t, confirmed)
	require.Equal(t, []upgradeTool{upgradeTypeScript}, tools)
}

func TestUpgradeDetectionStopsAtItsWalkLimit(t *testing.T) {
	limit := upgradeWalkLimit
	t.Cleanup(func() { upgradeWalkLimit = limit })
	upgradeWalkLimit = 3
	root := writeProject(t, map[string]string{"a/1.txt": "", "a/2.txt": "", "a/3.txt": "", "z/main.py": "import daytona\n"})
	_, _, err := detectUpgradeTools(root)
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	upgradeWalkLimit = limit
	tools, _, err := detectUpgradeTools(root)
	require.NoError(t, err)
	require.Equal(t, []upgradeTool{upgradePython}, tools)
}

// Without SDK evidence, the first tool's refusal may only mean "no Daytona
// code in this language": the second still runs, and checks the tree itself.
func TestUpgradeRunsBothToolsWhenNoSDKReferenceDecided(t *testing.T) {
	setVersion(t, "2.3.0")
	root := writeProject(t, map[string]string{"package.json": `{"devDependencies":{"prettier":"^3"}}`, "main.py": "print(1)\n"})
	calls := fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true}, 2, 0)

	_, stderr, code := run(t, cfgDir(t), nil, "upgrade", root)

	require.Equal(t, 2, code)
	require.Contains(t, stderr, "the TypeScript/JavaScript migration tool exited with code 2")
	require.Len(t, *calls, 2)
	require.Equal(t, []string{"--from", "daytona-upgrade>=2.0.0,<=2.3.0", "daytona-upgrade", root}, (*calls)[1].args)
}

func TestUpgradePassesYesToNpxOnly(t *testing.T) {
	setVersion(t, "2.3.0")
	for _, args := range [][]string{{"--yes"}, {"-y"}, {".", "--dry", "-y"}} {
		require.Equal(t, "--yes", upgradeToolArgs(upgradeTypeScript, args, false)[0], args)
		require.Equal(t, "--from", upgradeToolArgs(upgradePython, args, false)[0], args)
	}
	for _, args := range [][]string{{"."}, {".", "--", "--yes"}, {".", "-xyz"}, {"-yes"}, {"--yes=false"}} {
		require.Equal(t, "@daytona/upgrade@2.0.0-0 - 2.3.0", upgradeToolArgs(upgradeTypeScript, args, false)[0], args)
	}
}

func TestUpgradeHintsAtTheLatestToolForAPreReleaseCLI(t *testing.T) {
	failed := exec.Command("sh", "-c", "exit 1").Run()
	setVersion(t, "2.6.0-alpha.2")
	details := cerr.DetailsOf(upgradeExitError(context.Background(), upgradeTypeScript, failed))
	require.Contains(t, details.Hint, "run `npx @daytona/upgrade` for the latest release")
	setVersion(t, "2.6.0")
	require.Empty(t, cerr.DetailsOf(upgradeExitError(context.Background(), upgradeTypeScript, failed)).Hint)
}

// When both runners fail (no pre-release of either tool is published), the
// hint names both latest-release commands.
func TestUpgradeHintNamesEveryFailedToolForAPreReleaseCLI(t *testing.T) {
	setVersion(t, "2.6.0-alpha.2")
	root := writeProject(t, map[string]string{
		"package.json": `{"dependencies":{"@daytona/sdk":"^2"}}`, "requirements.txt": "daytona\n",
	})
	fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true}, 1, 1)
	_, stderr, code := run(t, cfgDir(t), nil, "upgrade", root)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "if npx or uvx found none, run `npx @daytona/upgrade` or `uvx daytona-upgrade` for the latest release")

	fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true}, 0, 1)
	_, stderr, _ = run(t, cfgDir(t), nil, "upgrade", root)
	require.Contains(t, stderr, "if uvx found none, run `uvx daytona-upgrade` for the latest release")
}

// The second tool skips its Git check only when the first one ran it and
// succeeded: a runner that failed before starting the tool (a registry
// error, no matching version) checked nothing.
func TestUpgradeForcesTheSecondToolOnlyAfterTheFirstSucceeded(t *testing.T) {
	setVersion(t, "2.3.0")
	root := writeProject(t, map[string]string{
		"package.json": `{"dependencies":{"@daytona/sdk":"^2"}}`, "requirements.txt": "daytona\n",
	})
	for _, tc := range []struct {
		first int
		force bool
	}{{0, true}, {1, false}, {3, false}} {
		calls := fakeUpgradeRunners(t, map[string]bool{"npx": true, "uvx": true}, tc.first)
		_, stderr, code := run(t, cfgDir(t), nil, "upgrade", root, "-y")
		require.Equal(t, tc.first, code, stderr)
		require.Len(t, *calls, 2, tc.first)
		want := []string{"--from", "daytona-upgrade>=2.0.0,<=2.3.0", "daytona-upgrade"}
		if tc.force {
			want = append(want, "--force")
		}
		require.Equal(t, append(want, root, "-y"), (*calls)[1].args, tc.first)
	}
}
