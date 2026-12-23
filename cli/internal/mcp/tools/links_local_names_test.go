// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/daytona/clients/cli/gen/api"
)

// Names a command must never carry: paths on some client, names Windows does
// not allow, and names some shell, native argument passing or curl's form
// grammar reads differently.
var unsafeCommandNames = []string{
	`q3\..\..\.git\hooks\pre-commit`,
	`..\..\.ssh\id_ed25519`,
	`C:\Users\Public\x.txt`,
	`C:x.txt`,
	`x.txt:stream`,
	`x';Write-Output EXTRA;#.txt`,
	"x\u2019;Write-Output EXTRA;#.txt",
	`a b" -o "c`,
	`a"b`,
	"a b.txt",
	"a;type=text.txt",
	"a,b.txt",
	"a&b.txt",
	"a%PATH%b.txt",
	"a|b.txt",
	"a^b.txt",
	"a$b.txt",
	"a`b.txt",
	"a*b.txt",
	"CON",
	"nul.txt",
	"r\u00e9sum\u00e9.pdf",
	"\uff3c..\uff3cx",
	"report.txt.",
	"report.",
	"..",
	". .",
}

func TestFileCommandRefusesNamesThatAreNotPlainOnEveryClient(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, name := range unsafeCommandNames {
			// When, then.
			assert.Empty(t, FileCommand(method, "/remote/"+name, "https://download.example/signed"), "%s %q", method, name)
		}
	}
}

func TestFileCommandRefusesURLsThatEndAQuotedWord(t *testing.T) {
	for _, url := range []string{"https://download.example/a'b", "https://download.example/a\u2018b", `https://download.example/a"b`, "https://download.example/a b", "https://download.example/a\\b", "https://download.example/a^b", ""} {
		assert.Empty(t, FileCommand(http.MethodGet, "/remote/out.txt", url), url)
	}
}

func TestFileLinkToolsReturnOnlyTheURLForUnsafeNames(t *testing.T) {
	for _, tool := range []string{"sandbox_download_url", "sandbox_upload_url"} {
		for _, name := range unsafeCommandNames {
			t.Run(tool+"/"+name, func(t *testing.T) {
				// Given: a sandbox file whose name is unsafe as a local name.
				runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
					switch req.URL.Path {
					case "/sandboxes/s1":
						_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","region_id":"region"}`)
					case "/sandboxes/s1/files/sign":
						var request gen.SignSandboxFileUrlRequest
						assert.NoError(t, json.NewDecoder(req.Body).Decode(&request))
						assert.Equal(t, "/tmp/"+name, request.Path)
						_ = json.NewEncoder(w).Encode(gen.SignedFileUrl{Url: "https://download.example/signed", ExpiresAt: request.ExpiresAt, Path: request.Path, Method: request.Method, Signature: "sig"})
					default:
						t.Errorf("unexpected request %s", req.URL.Path)
						w.WriteHeader(500)
					}
				})
				client, definitions := projectClient(t, runtime)
				// When.
				result := callProject(t, client, definitions[tool], map[string]any{"sandbox": "s1", "path": "/tmp/" + name})
				// Then: the link comes without a command, and the note says why.
				require.False(t, result.IsError)
				out, ok := result.StructuredContent.(map[string]any)
				require.True(t, ok)
				assert.Equal(t, "https://download.example/signed", out["url"])
				assert.Equal(t, "", out["command"])
				assert.Contains(t, out["note"], "No command")
				if tool == "sandbox_upload_url" {
					assert.Contains(t, out["note"], "multipart form field file")
				} else {
					assert.Contains(t, out["note"], "local file name you choose")
				}
			})
		}
	}
}

func TestFileLinkToolsKeepTheCommandForPlainNames(t *testing.T) {
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","region_id":"region"}`)
		case "/sandboxes/s1/files/sign":
			var request gen.SignSandboxFileUrlRequest
			assert.NoError(t, json.NewDecoder(req.Body).Decode(&request))
			_ = json.NewEncoder(w).Encode(gen.SignedFileUrl{Url: "https://download.example/signed", ExpiresAt: request.ExpiresAt, Path: request.Path, Method: request.Method, Signature: "sig"})
		default:
			w.WriteHeader(500)
		}
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "/tmp/report.txt"})
	// Then.
	require.False(t, result.IsError)
	out, ok := result.StructuredContent.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "curl -gfsSL -o 'report.txt' 'https://download.example/signed'", out["command"])
	assert.NotContains(t, out, "note")
}

// requiredShellsEnv names the PowerShell executables that must run, so a CI
// job cannot pass by skipping them.
const requiredShellsEnv = "DAYTONA_TEST_REQUIRE_SHELLS"

// argvStubEnv makes this test binary print its arguments instead of running
// the tests: it stands in for curl.exe in TestFileCommandArgumentsInPowerShell.
const argvStubEnv = "DAYTONA_TEST_PRINT_ARGV"

func TestMain(m *testing.M) {
	if os.Getenv(argvStubEnv) == "1" {
		for _, arg := range os.Args[1:] {
			fmt.Printf("[%s]\n", arg)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// argvStub returns a directory holding a curl.exe that prints its arguments.
func argvStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	stub := filepath.Join(dir, "curl.exe")
	if runtime.GOOS != "windows" {
		require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"[$a]\"; done\n"), 0o700))
		return dir
	}
	self, err := os.Executable()
	require.NoError(t, err)
	data, err := os.ReadFile(self)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(stub, data, 0o700))
	return dir
}

// psArgv runs command in PowerShell with the curl.exe of stubDir and returns
// the arguments it received. legacy selects the native argument passing of
// Windows PowerShell 5.1.
func psArgv(t *testing.T, shell, stubDir string, legacy bool, command string) []string {
	t.Helper()
	mode := "Standard"
	if legacy {
		mode = "Legacy"
	}
	script := "$PSNativeCommandArgumentPassing = '" + mode + "'; $env:PATH = '" + strings.ReplaceAll(stubDir, "'", "''") + "' + [IO.Path]::PathSeparator + $env:PATH; " +
		"Invoke-Expression ($env:CMD -replace '^curl ', 'curl.exe ')"
	cmd := exec.CommandContext(t.Context(), shell, "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(cmd.Environ(), "CMD="+command, argvStubEnv+"=1")
	output, err := cmd.Output()
	require.NoError(t, err, "%s", output)
	var args []string
	for _, line := range strings.Split(strings.TrimSpace(strings.ReplaceAll(string(output), "\r\n", "\n")), "\n") {
		args = append(args, strings.TrimSuffix(strings.TrimPrefix(line, "["), "]"))
	}
	return args
}

// The returned command passes the name and the link to curl.exe as given in
// PowerShell, with the native argument passing of PowerShell 7 and of
// Windows PowerShell 5.1.
func TestFileCommandArgumentsInPowerShell(t *testing.T) {
	var shells []string
	for _, shell := range []string{"pwsh", "powershell"} {
		// A stand-in that runs nothing (as some emulators ship) is no shell.
		probe, err := exec.CommandContext(t.Context(), shell, "-NoProfile", "-NonInteractive", "-Command", "Write-Output ok").Output()
		switch {
		case err == nil && strings.TrimSpace(string(probe)) == "ok":
			shells = append(shells, shell)
		case slices.Contains(strings.Fields(os.Getenv(requiredShellsEnv)), shell):
			t.Fatalf("%s is required but does not run: %v", shell, err)
		default:
			t.Logf("%s is not available; skipped", shell)
		}
	}
	if len(shells) == 0 {
		t.Skip("no PowerShell available")
	}
	url := "https://download.example/signed?a=1&b=$(x);c=[1]{2}!*%20#f"
	stubDir := argvStub(t)
	for _, shell := range shells {
		for _, legacy := range []bool{false, true} {
			for _, name := range []string{"report.txt", "-x+y_z.tar.gz", "a.b-c"} {
				for _, method := range []string{http.MethodGet, http.MethodPost} {
					command := FileCommand(method, "/remote/"+name, url)
					require.NotEmpty(t, command, name)
					// When.
					args := psArgv(t, shell, stubDir, legacy, command)
					// Then: one call, the name and the link each one argument.
					local := name
					if strings.HasPrefix(name, "-") {
						local = "./" + name
					}
					if method == http.MethodGet {
						require.Equal(t, []string{"-gfsSL", "-o", local, url}, args, "%s legacy=%v %s", shell, legacy, command)
					} else {
						require.Equal(t, []string{"-gfsS", "-F", "file=@" + local, url}, args, "%s legacy=%v %s", shell, legacy, command)
					}
				}
			}
		}
	}
}
