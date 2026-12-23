// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/daytona/clients/cli/gen/api"
)

// Names a command must never carry: paths on some client, or names that end
// a single-quoted word in POSIX shells or PowerShell.
var unsafeCommandNames = []string{
	`q3\..\..\.git\hooks\pre-commit`,
	`..\..\.ssh\id_ed25519`,
	`C:\Users\Public\x.txt`,
	`C:x.txt`,
	`x.txt:stream`,
	`x';Write-Output EXTRA;#.txt`,
	"x\u2019;Write-Output EXTRA;#.txt",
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
	for _, url := range []string{"https://download.example/a'b", "https://download.example/a\u2018b"} {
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
				assert.NotContains(t, out, "command")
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

// The returned command is one statement in PowerShell too, whatever the
// name holds besides the characters FileCommand refuses.
func TestFileCommandIsOnePowerShellStatement(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not installed")
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, name := range []string{`x;Write-Output EXTRA;#.txt`, "x\";$(Write-Output EXTRA)`;#.txt", "-x & y | z.txt"} {
			command := FileCommand(method, "/remote/"+name, "https://download.example/signed?a=1&b=$(x);c")
			require.NotEmpty(t, command, name)
			// When: PowerShell parses the command.
			script := `$e = $null; $a = [System.Management.Automation.Language.Parser]::ParseInput($env:CMD, [ref]$null, [ref]$e); ` +
				`if ($e.Count) { 'error' } else { $a.EndBlock.Statements.Count; $a.EndBlock.Statements[0].PipelineElements[0].CommandElements | ForEach-Object { $_.Value } }`
			cmd := exec.CommandContext(t.Context(), pwsh, "-NoProfile", "-NonInteractive", "-Command", script)
			cmd.Env = append(cmd.Environ(), "CMD="+command)
			output, err := cmd.Output()
			require.NoError(t, err)
			// Then: one statement whose arguments are the name and the URL as given.
			lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(output), "\r\n", "\n")), "\n")
			require.Equal(t, "1", lines[0], "%s: %s", command, output)
			require.Equal(t, "https://download.example/signed?a=1&b=$(x);c", lines[len(lines)-1])
		}
	}
}
