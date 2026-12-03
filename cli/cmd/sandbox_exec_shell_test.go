// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
)

const execShellExited = `{"id":"proc","state":"terminal","kind":"exec","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z","reason":"exited","exitCode":0,"logs":{"frames":[],"nextCursor":"","truncatedHead":false,"eof":true}}`

func runExecCapturingBody(t *testing.T, args ...string) string {
	t.Helper()
	withEmptyStdin(t)
	var sent string
	_, _, err := runToolboxCLI(t, append([]string{"sandbox", "exec", "sbx"}, args...), []toolboxExpectedRequest{
		{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")},
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, query: url.Values{"logs": {"base64"}, "waitMs": {"1000"}}, response: execShellExited, check: func(_ *testing.T, _ *http.Request, body []byte) {
			sent = string(body)
		}},
	})
	require.NoError(t, err)
	return sent
}

// Without --shell, exec sends the exact bytes it always has: the words as
// argv, no shell fields.
func TestExecWithoutShellSendsTheSameArgvRequest(t *testing.T) {
	body := runExecCapturingBody(t, "--cwd", "/work", "--", "echo", "$HOME", "a b")
	assert.Equal(t, `{"argv":["echo","$HOME","a b"],"cwd":"/work","stdin":"open"}`, body)

	body = runExecCapturingBody(t, "--shell=false", "--", "echo", "$HOME")
	assert.Equal(t, `{"argv":["echo","$HOME"],"stdin":"open"}`, body)

	// --login=false asks for nothing, so it is accepted without --shell and
	// changes nothing.
	body = runExecCapturingBody(t, "--login=false", "--", "echo", "$HOME")
	assert.Equal(t, `{"argv":["echo","$HOME"],"stdin":"open"}`, body)
}

func TestExecShellSendsOneShellCommandLine(t *testing.T) {
	body := runExecCapturingBody(t, "--shell", "--", "echo", "$HOME", "'a  b'", "|", "wc", "-c")
	assert.JSONEq(t, `{"shellCommand":"echo $HOME 'a  b' | wc -c","stdin":"open"}`, body)
}

func TestExecShellLoginSelectsALoginShell(t *testing.T) {
	body := runExecCapturingBody(t, "--shell", "--login", "--", "echo $PATH")
	assert.JSONEq(t, `{"shellCommand":"echo $PATH","login":true,"stdin":"open"}`, body)

	body = runExecCapturingBody(t, "--shell", "--login=false", "--", "echo $PATH")
	assert.JSONEq(t, `{"shellCommand":"echo $PATH","login":false,"stdin":"open"}`, body)
}

// exec --shell builds the command line exactly as session run does: the
// words joined with single spaces, nothing quoted, escaped or dropped (an
// empty word leaves two spaces).
func TestExecShellJoinsWordsLikeSessionRun(t *testing.T) {
	words := []string{"printf", "%s\\n", `"$X"`, "", "a  b", "*.go", `it's`}
	const want = `printf %s\n "$X"  a  b *.go it's`
	got, err := shellCommandLine(words)
	require.NoError(t, err)
	require.Equal(t, want, got)

	execBody := runExecCapturingBody(t, append([]string{"--shell", "--"}, words...)...)
	assert.JSONEq(t, `{"shellCommand":`+jsonString(t, want)+`,"stdin":"open"}`, execBody)

	withEmptyStdin(t)
	_, _, err = runToolboxCLI(t, append([]string{"sandbox", "session", "run", "sbx", "s1", "--"}, words...), []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, query: url.Values{"logs": {"base64"}, "waitMs": {"1000"}}, response: execShellExited, check: func(t *testing.T, _ *http.Request, body []byte) {
			assert.JSONEq(t, `{"kind":"exec","sessionId":"s1","shellCommand":`+jsonString(t, want)+`,"stdin":"open"}`, string(body))
		}},
	})
	require.NoError(t, err)
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	encoded, err := json.Marshal(s)
	require.NoError(t, err)
	return string(encoded)
}

func TestExecShellFlagsAreCheckedBeforeAnyRequest(t *testing.T) {
	for _, args := range [][]string{
		{"sandbox", "exec", "sbx", "--login", "--", "true"},
		{"sandbox", "exec", "sbx", "--shell=false", "--login", "--", "true"},
		{"sandbox", "exec", "sbx", "--shell", "--", " "},
		{"sandbox", "exec", "sbx", "--shell", "--", "", " "},
		{"sandbox", "exec", "sbx", "--shell"},
	} {
		_, _, err := runToolboxCLI(t, args, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v: %v", args, err)
	}
}
