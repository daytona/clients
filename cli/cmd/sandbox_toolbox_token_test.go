// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// toolboxOperationCase runs one toolbox command until its first toolbox
// request and pins the operations of the sandbox access token it minted.
type toolboxOperationCase struct {
	// command is the command's key in toolboxOperations.
	command    string
	args       []string
	expected   []toolboxExpectedRequest
	operations []any
}

func toolboxOperationCases(t *testing.T) []toolboxOperationCase {
	src := filepath.Join(t.TempDir(), "source")
	require.NoError(t, os.WriteFile(src, []byte("payload"), 0o600))
	detail := toolboxExpectedRequest{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")}
	notFound := `{"code":"PROCESS_NOT_FOUND","message":"process p1 not found"}`
	toolbox := func(method, path string) []toolboxExpectedRequest {
		return []toolboxExpectedRequest{detail, {method: method, path: "/test-tools/sbx" + path, status: 404, auth: true, response: notFound}}
	}
	exec := []any{"toolbox:exec"}
	return []toolboxOperationCase{
		{command: "sandbox exec", args: []string{"sandbox", "exec", "sbx", "--", "true"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, response: `{"id":"proc","state":"terminal","kind":"exec","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z","reason":"exited","exitCode":0,"logs":{"frames":[],"nextCursor":"c1","truncatedHead":false,"eof":true}}`}}, operations: exec},
		{command: "sandbox process list", args: []string{"sandbox", "process", "list", "sbx"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodGet, path: "/test-tools/sbx/processes", status: 200, auth: true, response: `{"items":[]}`}}, operations: exec},
		{command: "sandbox process get", args: []string{"sandbox", "process", "get", "sbx", "p1"}, expected: toolbox(http.MethodGet, "/processes/p1"), operations: exec},
		{command: "sandbox process wait", args: []string{"sandbox", "process", "wait", "sbx", "p1"}, expected: toolbox(http.MethodGet, "/processes/p1/wait"), operations: exec},
		{command: "sandbox process signal", args: []string{"sandbox", "process", "signal", "sbx", "p1", "TERM"}, expected: toolbox(http.MethodPost, "/processes/p1/signals"), operations: exec},
		{command: "sandbox process kill", args: []string{"sandbox", "process", "kill", "sbx", "p1"}, expected: toolbox(http.MethodPost, "/processes/p1/signals"), operations: exec},
		{command: "sandbox process kill-all", args: []string{"sandbox", "process", "kill-all", "sbx", "--tag", "build.1"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodPost, path: "/test-tools/sbx/processes:kill", status: 200, auth: true, response: `{"processIds":[]}`}}, operations: exec},
		{command: "sandbox process attach", args: []string{"sandbox", "process", "attach", "sbx", "p1"}, expected: toolbox(http.MethodGet, "/processes/p1"), operations: exec},
		{command: "sandbox process logs", args: []string{"sandbox", "process", "logs", "sbx", "p1"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodGet, path: "/test-tools/sbx/processes/p1/logs", status: 200, auth: true, response: `{"frames":[],"nextCursor":"c1","truncatedHead":false,"eof":true}`}}, operations: exec},
		{command: "sandbox session create", args: []string{"sandbox", "session", "create", "sbx"}, expected: toolbox(http.MethodPost, "/processes"), operations: exec},
		{command: "sandbox session list", args: []string{"sandbox", "session", "list", "sbx"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodGet, path: "/test-tools/sbx/processes", status: 200, auth: true, response: `{"items":[]}`}}, operations: exec},
		{command: "sandbox session get", args: []string{"sandbox", "session", "get", "sbx", "p1"}, expected: toolbox(http.MethodGet, "/processes/p1"), operations: exec},
		{command: "sandbox session run", args: []string{"sandbox", "session", "run", "sbx", "p1", "--", "true"}, expected: toolbox(http.MethodPost, "/processes"), operations: exec},
		{command: "sandbox session start", args: []string{"sandbox", "session", "start", "sbx", "p1", "--", "true"}, expected: toolbox(http.MethodPost, "/processes"), operations: exec},
		{command: "sandbox session commands", args: []string{"sandbox", "session", "commands", "sbx", "p1"}, expected: toolbox(http.MethodGet, "/processes/p1"), operations: exec},
		{command: "sandbox session delete", args: []string{"sandbox", "session", "delete", "sbx", "p1", "--yes"}, expected: toolbox(http.MethodGet, "/processes/p1"), operations: exec},
		{command: "sandbox cp", args: []string{"sandbox", "cp", src, "sbx:/destination"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodGet, path: "/test-tools/sbx/files/info", status: 403, auth: true, response: `{"code":"FILE_ACCESS_DENIED","message":"denied"}`}}, operations: []any{"toolbox:fs"}},
		{command: "sandbox cp -r", args: []string{"sandbox", "cp", "-r", "sbx:/remote", filepath.Join(t.TempDir(), "out")}, expected: []toolboxExpectedRequest{detail, {method: http.MethodPost, path: "/test-tools/sbx/processes", status: 400, auth: true, response: `{"code":"PROCESS_START_FAILED","source":"DAYTONA_DAEMON","message":"cannot start command"}`}}, operations: exec},
		{command: "sandbox port list", args: []string{"sandbox", "port", "list", "sbx"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodGet, path: "/test-tools/sbx/port", status: 200, auth: true, response: `{"ports":[]}`}}, operations: []any{}},
		{command: "sandbox port in-use", args: []string{"sandbox", "port", "in-use", "sbx", "3000"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodGet, path: "/test-tools/sbx/port/3000/in-use", status: 200, auth: true, response: `{"isInUse":false}`}}, operations: []any{}},
		{command: "sandbox restart", args: []string{"sandbox", "restart", restartID}, expected: []toolboxExpectedRequest{inPlaceResolve(), inPlaceAccepted(), versionProbe(http.StatusNotFound, "NOT_FOUND")}, operations: []any{}},
		{command: "sandbox docker status", args: []string{"sandbox", "docker", "status", "sbx"}, expected: []toolboxExpectedRequest{detail, {method: http.MethodGet, path: "/test-tools/sbx/docker/status", status: 200, auth: true, response: `{"state":"ready","owner":"daemon"}`}}, operations: []any{"toolbox"}},
	}
}

func TestToolboxCommands_mintSandboxAccessTokenLimitedToTheirOperations(t *testing.T) {
	for _, tc := range toolboxOperationCases(t) {
		t.Run(tc.command, func(t *testing.T) {
			// Given a static API key.
			var mints []map[string]any
			// When the command reaches the toolbox.
			_, _, _ = runToolboxCLIWithOptions(t, runToolboxCLIOptions{output: "json", mints: &mints}, tc.args, tc.expected)
			// Then it minted one short-lived token limited to its operations and
			// no preview ports (the harness checks the toolbox bearer is that
			// token, never the API key).
			require.Len(t, mints, 1)
			require.Equal(t, map[string]any{"operations": tc.operations, "ports": []any{}, "ttl_seconds": float64(300)}, mints[0])
		})
	}
}

func TestToolboxOperations_listEveryToolboxCommandOnce_andEachIsPinned(t *testing.T) {
	// Every command that builds a toolbox client is listed in
	// toolboxOperations (an unlisted one fails before minting), so the list
	// is the inventory of toolbox commands: each entry names a real command
	// and has a case above that runs it and pins its operations.
	root := NewRoot(io.Discard, io.Discard)
	pinned := map[string]bool{}
	for _, tc := range toolboxOperationCases(t) {
		require.False(t, pinned[tc.command], "%q is pinned twice", tc.command)
		pinned[tc.command] = true
	}
	for command := range toolboxOperations {
		path := strings.Fields(strings.TrimSuffix(command, " -r"))
		found, rest, err := root.Find(path)
		require.NoError(t, err, command)
		require.Empty(t, rest, "%q names no command", command)
		require.Equal(t, command, cpCommandKey(found, strings.HasSuffix(command, " -r")), "%q is not a command path", command)
		assert.True(t, pinned[command], "toolbox command %q has no case pinning its operations", command)
	}
	for command := range pinned {
		assert.Contains(t, toolboxOperations, command, "pinned command %q is not listed in toolboxOperations", command)
	}
}

func TestToolboxOperationsFor_refusesACommandThatIsNotListed(t *testing.T) {
	_, err := toolboxOperationsFor("sandbox nothing")
	require.ErrorContains(t, err, `no sandbox access token operations are listed for "sandbox nothing"`)
}

func TestSandboxCP_mintsNoSandboxAccessToken_whenItMakesNoToolboxRequest(t *testing.T) {
	src := filepath.Join(t.TempDir(), "in.txt")
	require.NoError(t, os.WriteFile(src, []byte("payload"), 0o600))
	detail := toolboxExpectedRequest{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")}
	for _, tc := range []struct {
		name     string
		args     []string
		expected []toolboxExpectedRequest
	}{
		{
			name: "download of one file",
			args: []string{"sandbox", "cp", "sbx:/tmp/demo.txt", filepath.Join(t.TempDir(), "out.txt")},
			expected: []toolboxExpectedRequest{
				detail,
				{method: http.MethodPost, path: "/sandboxes/sbx/files/sign", status: 200, auth: true, response: signedFileURLFixture(t, "GET", "/tmp/demo.txt")},
				{method: http.MethodGet, path: "/test-tools/sbx/files/download", status: 200, auth: false, responseContentType: "application/octet-stream", response: `payload`},
			},
		},
		{
			name: "upload of one file into a directory",
			args: []string{"sandbox", "cp", src, "sbx:/tmp/"},
			expected: []toolboxExpectedRequest{
				detail,
				{method: http.MethodPost, path: "/sandboxes/sbx/files/sign", status: 200, auth: true, response: signedFileURLFixture(t, "POST", "/tmp/in.txt")},
				{method: http.MethodPost, path: "/test-tools/sbx/files/upload", status: 200, auth: false},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a copy that moves the file over a pre-signed URL only.
			var mints []map[string]any
			// When copying.
			_, _, err := runToolboxCLIWithOptions(t, runToolboxCLIOptions{output: "json", mints: &mints}, tc.args, tc.expected)
			// Then no sandbox access token is minted.
			require.NoError(t, err)
			require.Empty(t, mints)
		})
	}
}

func TestToolboxCommands_returnTheMintError_withoutFallingBackToTheAPICredential(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		exit   int
	}{
		{"forbidden", http.StatusForbidden, `{"code":"FORBIDDEN","message":"not permitted","source":"DAYTONA_API"}`, cerr.ExitForbidden},
		{"unavailable", http.StatusServiceUnavailable, `{"code":"SERVICE_UNAVAILABLE","message":"temporarily unavailable","source":"DAYTONA_API"}`, cerr.ExitFailure},
		{"empty token", http.StatusCreated, `{"access_token":"","token_type":"Bearer","expires_at":"2099-01-01T00:00:00Z","operations":[]}`, cerr.ExitFailure},
		{"no expiry", http.StatusCreated, `{"access_token":"tok","token_type":"Bearer","operations":[]}`, cerr.ExitFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given an API that refuses to mint a sandbox access token.
			serverURL := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/sandboxes/sbx":
					_, _ = io.WriteString(w, strings.ReplaceAll(toolboxSandboxDetailFixture("sbx", "linux", "running"), "__SERVER__", serverURL))
				case isSandboxAccessTokenMint(r):
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					t.Errorf("unexpected request %s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer srv.Close()
			serverURL = srv.URL
			// When a toolbox command runs.
			_, _, code := run(t, cfgDir(t), nil, "--api-url", srv.URL, "--api-key", "k", "-o", "json", "sandbox", "port", "list", "sbx")
			// Then the mint's failure is the command's, and no toolbox request is
			// sent with the API key instead.
			require.Equal(t, tc.exit, code)
		})
	}
}

// tokenLedger mints sandbox access tokens with a fixed lifetime and checks
// that every toolbox request carries one that has not expired.
type tokenLedger struct {
	t        *testing.T
	lifetime time.Duration
	mu       sync.Mutex
	expiry   map[string]time.Time
	minted   int
}

func (l *tokenLedger) mint(w http.ResponseWriter, r *http.Request) {
	assert.Equal(l.t, "Bearer k", r.Header.Get("Authorization"))
	body, _ := io.ReadAll(r.Body)
	l.mu.Lock()
	l.minted++
	token := fmt.Sprintf("sandbox-access-token-%d", l.minted)
	// expires_at goes over the wire in whole seconds: record what was sent.
	expiresAt := time.Now().Add(l.lifetime).Truncate(time.Second)
	l.expiry[token] = expiresAt
	l.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, sandboxAccessTokenResponse(token, expiresAt, body))
}

func (l *tokenLedger) check(r *http.Request) string {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	l.mu.Lock()
	defer l.mu.Unlock()
	expiresAt, ok := l.expiry[token]
	if assert.True(l.t, ok, "toolbox request with %q, not a minted sandbox access token", token) {
		assert.True(l.t, time.Now().Before(expiresAt), "toolbox request with an expired sandbox access token")
	}
	return token
}

func TestProcessWait_mintsANewSandboxAccessToken_whenTheCurrentOneNearsItsExpiry(t *testing.T) {
	// Given tokens that live about 2s (expires_at is whole seconds) and a
	// process that runs for 3s.
	ledger := &tokenLedger{t: t, lifetime: 2 * time.Second, expiry: map[string]time.Time{}}
	started := time.Now()
	var used []string
	serverURL := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/sandboxes/sbx":
			_, _ = io.WriteString(w, strings.ReplaceAll(toolboxSandboxDetailFixture("sbx", "linux", "running"), "__SERVER__", serverURL))
		case isSandboxAccessTokenMint(r):
			ledger.mint(w, r)
		case r.URL.Path == "/test-tools/sbx/processes/p1/wait":
			used = append(used, ledger.check(r))
			if time.Since(started) < 3*time.Second {
				time.Sleep(150 * time.Millisecond)
				_, _ = io.WriteString(w, `{"reason":"timed_out"}`)
				return
			}
			_, _ = io.WriteString(w, `{"reason":"exited","exitCode":0}`)
		case r.URL.Path == "/test-tools/sbx/processes/p1":
			used = append(used, ledger.check(r))
			_, _ = io.WriteString(w, `{"id":"p1","kind":"exec","state":"running","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL
	// When waiting for it.
	_, stderr, code := run(t, cfgDir(t), nil, "--api-url", srv.URL, "--api-key", "k", "-o", "json", "sandbox", "process", "wait", "sbx", "p1", "--timeout", "10s")
	// Then the wait succeeds, minting again before each token expired.
	require.Equal(t, 0, code, stderr)
	require.GreaterOrEqual(t, ledger.minted, 2)
	require.Equal(t, "sandbox-access-token-1", used[0])
	require.Equal(t, fmt.Sprintf("sandbox-access-token-%d", ledger.minted), used[len(used)-1])
}

func TestToolboxRequest_mintsOnceMoreAndRetries_whenTheToolboxRefusesTheToken(t *testing.T) {
	for _, tc := range []struct {
		name     string
		refusals int
		code     int
	}{
		{"a refused token is replaced", 1, 0},
		{"a refused replacement stands", 2, cerr.ExitAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a toolbox that refuses the first tokens it sees.
			ledger := &tokenLedger{t: t, lifetime: 5 * time.Minute, expiry: map[string]time.Time{}}
			var seen []string
			serverURL := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/sandboxes/sbx":
					_, _ = io.WriteString(w, strings.ReplaceAll(toolboxSandboxDetailFixture("sbx", "linux", "running"), "__SERVER__", serverURL))
				case isSandboxAccessTokenMint(r):
					ledger.mint(w, r)
				case r.URL.Path == "/test-tools/sbx/port":
					seen = append(seen, ledger.check(r))
					if len(seen) <= tc.refusals {
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED","message":"unauthorized","source":"DAYTONA_PROXY"}`)
						return
					}
					_, _ = io.WriteString(w, `{"ports":[3000]}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer srv.Close()
			serverURL = srv.URL
			// When listing ports.
			_, stderr, code := run(t, cfgDir(t), nil, "--api-url", srv.URL, "--api-key", "k", "-o", "json", "sandbox", "port", "list", "sbx")
			// Then the request is retried once, with a newly minted token.
			require.Equal(t, tc.code, code, stderr)
			if tc.code != 0 {
				// A refusal that stands names the sandbox access token, not
				// the API credential, which minted it.
				require.Contains(t, stderr, "refused the sandbox access token")
				require.NotContains(t, stderr, "project credential")
				require.NotContains(t, stderr, "write:sandboxes")
			}
			require.Equal(t, []string{"sandbox-access-token-1", "sandbox-access-token-2"}, seen)
			require.Equal(t, 2, ledger.minted)
		})
	}
}

func TestProcessAttach_sendsTheSandboxAccessTokenOnTheAttachSocket(t *testing.T) {
	// Given a process the CLI attaches to.
	var attachToken string
	mints := 0
	serverURL := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerSandboxAccessTokenMint(w, r) {
			mints++
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/sandboxes/sbx":
			_, _ = io.WriteString(w, strings.ReplaceAll(toolboxSandboxDetailFixture("sbx", "linux", "running"), "__SERVER__", serverURL))
		case "/test-tools/sbx/processes/p1/attach":
			attachToken = r.Header.Get("Authorization")
			assert.Empty(t, r.URL.RawQuery, "the attach URL carries no credential")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"PROCESS_NOT_FOUND","message":"missing"}`)
		case "/test-tools/sbx/processes/p1":
			assert.Equal(t, "Bearer "+testSandboxAccessToken, r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"id":"p1","kind":"pty","state":"running","stdin":"open","cwd":"/","keepLogs":"until_cleanup","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL
	// When attaching.
	_, stderr, code := run(t, cfgDir(t), nil, "--api-url", srv.URL, "--api-key", "k", "-o", "json", "sandbox", "process", "attach", "sbx", "p1")
	// Then the socket's upgrade carried the sandbox access token in its
	// Authorization header, not the API key and not in the URL, and
	// the toolbox's not-found answer to it is what ended the command.
	require.Equal(t, cerr.ExitNotFound, code, stderr)
	require.Contains(t, stderr, "PROCESS_NOT_FOUND")
	require.Equal(t, "Bearer "+testSandboxAccessToken, attachToken)
	// One token serves the process read and the socket.
	require.Equal(t, 1, mints)
}
