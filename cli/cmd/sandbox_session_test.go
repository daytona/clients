// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sessionSandboxDetail() toolboxExpectedRequest {
	return toolboxExpectedRequest{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")}
}

const sessionRecord = `{"id":"s1","kind":"session","state":"running","stdin":"open","cwd":"/work","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-11-29T00:00:00Z","name":"dev","tag":"t1"}`

// withEmptyStdin makes the CLI's stdin an empty regular file, as a pipe with
// nothing in it.
func withEmptyStdin(t *testing.T) {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stdin-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	old := os.Stdin
	os.Stdin = file
	t.Cleanup(func() { os.Stdin = old })
}

func TestSessionCreateSendsTheShellSettings(t *testing.T) {
	stdout, _, err := runToolboxCLI(t, []string{"sandbox", "session", "create", "sbx", "--cwd", "/work", "--env", "MODE=dev", "--shell", "bash", "--login", "--name", "dev", "--tag", "t1"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, query: url.Values{}, response: sessionRecord, check: func(t *testing.T, _ *http.Request, body []byte) {
			assert.JSONEq(t, `{"kind":"session","cwd":"/work","env":{"MODE":"dev"},"shell":"bash","login":true,"name":"dev","tag":"t1"}`, string(body))
		}},
	})
	require.NoError(t, err)
	out := requireJSONStdout(t, stdout)
	require.Equal(t, "s1", out["id"])
	require.Equal(t, "session", out["kind"])
	require.Equal(t, "on_exit_ttl", out["keep_logs"])
}

func TestSessionCreateSendsOnlyTheKindByDefault(t *testing.T) {
	_, _, err := runToolboxCLI(t, []string{"sandbox", "session", "create", "sbx"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, response: sessionRecord, check: func(t *testing.T, _ *http.Request, body []byte) {
			assert.JSONEq(t, `{"kind":"session"}`, string(body))
		}},
	})
	require.NoError(t, err)

	_, _, err = runToolboxCLI(t, []string{"sandbox", "session", "create", "sbx", "--login=false"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, response: sessionRecord, check: func(t *testing.T, _ *http.Request, body []byte) {
			assert.JSONEq(t, `{"kind":"session","login":false}`, string(body))
		}},
	})
	require.NoError(t, err)
}

func TestSessionRunRunsTheCommandInTheSession(t *testing.T) {
	withEmptyStdin(t)
	stdout, _, err := runToolboxCLI(t, []string{"sandbox", "session", "run", "sbx", "s1", "--execution-timeout", "1500us", "--name", "step", "--", "echo", "$MODE", "in", "$PWD"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, query: url.Values{"logs": {"base64"}, "waitMs": {"1000"}}, response: `{"id":"c1","kind":"exec","sessionId":"s1","state":"terminal","stdin":"closed","cwd":"/work","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-11-29T00:00:00Z","reason":"exited","exitCode":3,"logs":{"frames":[{"channel":"stdout","cursor":"c1","data":"ZGV2IGluIC93b3JrCg==","timestamp":1}],"nextCursor":"c1","truncatedHead":false,"eof":true}}`, check: func(t *testing.T, _ *http.Request, body []byte) {
			assert.JSONEq(t, `{"kind":"exec","sessionId":"s1","shellCommand":"echo $MODE in $PWD","timeoutMs":2,"name":"step","stdin":"open"}`, string(body))
		}},
	})
	require.Equal(t, 3, cerr.ExitCode(err))
	require.Equal(t, cerr.SourceProcess, cerr.DetailsOf(err).Source)
	require.Equal(t, "dev in /work\n", stdout)
}

func TestSessionRunReportsAMissingSession(t *testing.T) {
	withEmptyStdin(t)
	_, _, err := runToolboxCLI(t, []string{"sandbox", "session", "run", "sbx", "nope", "--", "true"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 404, auth: true, response: `{"code":"SESSION_NOT_FOUND","message":"session nope not found"}`},
	})
	require.Equal(t, cerr.ExitNotFound, cerr.ExitCode(err))
	require.Contains(t, err.Error(), "SESSION_NOT_FOUND")
}

func TestSessionStartQueuesTheCommand(t *testing.T) {
	stdout, _, err := runToolboxCLI(t, []string{"sandbox", "session", "start", "sbx", "dev", "--", "sleep 5 && echo done"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, query: url.Values{}, response: `{"id":"c2","kind":"exec","sessionId":"s1","state":"running","stdin":"closed","cwd":"/work","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-11-29T00:00:00Z"}`, check: func(t *testing.T, _ *http.Request, body []byte) {
			assert.JSONEq(t, `{"kind":"exec","sessionId":"dev","shellCommand":"sleep 5 && echo done","stdin":"closed","keepLogs":"on_exit_ttl"}`, string(body))
		}},
	})
	require.NoError(t, err)
	out := requireJSONStdout(t, stdout)
	require.Equal(t, "c2", out["id"])
	require.Equal(t, "s1", out["session_id"])
}

func TestSessionListAndCommands(t *testing.T) {
	stdout, _, err := runToolboxCLI(t, []string{"sandbox", "session", "list", "sbx", "--state", "running"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodGet, path: "/test-tools/sbx/processes", status: 200, auth: true, query: url.Values{"kind": {"session"}, "state": {"running"}}, response: `{"items":[` + sessionRecord + `]}`},
	})
	require.NoError(t, err)
	items := requireJSONStdout(t, stdout)["items"].([]any)
	require.Len(t, items, 1)
	require.Equal(t, "s1", items[0].(map[string]any)["id"])

	stdout, _, err = runToolboxCLIWithOutput(t, "table", []string{"sandbox", "session", "commands", "sbx", "dev"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodGet, path: "/test-tools/sbx/processes/dev", status: 200, auth: true, response: sessionRecord},
		{method: http.MethodGet, path: "/test-tools/sbx/processes", status: 200, auth: true, query: url.Values{"sessionId": {"s1"}}, response: `{"items":[{"id":"c1","kind":"exec","sessionId":"s1","shellCommand":"export MODE=dev","state":"terminal","stdin":"closed","cwd":"/work","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-11-29T00:00:00Z","reason":"exited","exitCode":0},{"id":"c2","kind":"exec","sessionId":"s1","shellCommand":"sleep 60","state":"running","stdin":"closed","cwd":"/work","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-11-29T00:00:01Z"}]}`},
	})
	require.NoError(t, err)
	require.Contains(t, stdout, "COMMAND")
	require.Contains(t, stdout, "export MODE=dev")
	require.Contains(t, stdout, "sleep 60")
}

func TestSessionGetAndDelete(t *testing.T) {
	stdout, _, err := runToolboxCLI(t, []string{"sandbox", "session", "get", "sbx", "dev"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodGet, path: "/test-tools/sbx/processes/dev", status: 200, auth: true, response: sessionRecord},
	})
	require.NoError(t, err)
	require.Equal(t, "/work", requireJSONStdout(t, stdout)["cwd"])

	// A live name is resolved first; the delete names the stable id.
	stdout, _, err = runToolboxCLI(t, []string{"sandbox", "session", "delete", "sbx", "dev", "--yes"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodGet, path: "/test-tools/sbx/processes/dev", status: 200, auth: true, response: sessionRecord},
		{method: http.MethodDelete, path: "/test-tools/sbx/processes/s1", status: 204, auth: true},
	})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"id": "s1", "deleted": true}, requireJSONStdout(t, stdout))
}

func TestSessionCommandsRefuseAProcessThatIsNotASession(t *testing.T) {
	for _, verb := range []string{"get", "delete", "commands"} {
		_, _, err := runToolboxCLI(t, []string{"sandbox", "session", verb, "sbx", "p1", "--yes"}, []toolboxExpectedRequest{
			sessionSandboxDetail(),
			{method: http.MethodGet, path: "/test-tools/sbx/processes/p1", status: 200, auth: true, response: `{"id":"p1","kind":"exec","state":"running","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-11-29T00:00:00Z"}`},
		})
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), verb)
		require.Contains(t, err.Error(), "not a shell session", verb)
	}
}

func TestSessionInputIsCheckedBeforeAnyRequest(t *testing.T) {
	for _, args := range [][]string{
		{"run", "sbx", "s1"},
		{"run", "sbx", "s1", "--", " "},
		{"start", "sbx", "s1", "--", ""},
		{"run", "sbx", "s1", "--execution-timeout", "0s", "--", "true"},
		{"start", "sbx", "s1", "--name", "a b", "--", "true"},
		{"run", "sbx", "s1", "--name", "..", "--", "true"},
		{"create", "sbx", "--tag", ""},
		{"create", "sbx", "--name", "x/y"},
		{"create", "sbx", "--cwd", " "},
		{"create", "sbx", "--shell", ""},
		{"create", "sbx", "--env", "NOEQUALS"},
	} {
		_, _, err := runToolboxCLI(t, append([]string{"sandbox", "session"}, args...), nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v: %v", args, err)
	}
}

// sessionTestServer serves a test that needs control over the timing of a
// request (an interrupt mid-request) and so cannot use runToolboxCLI. Like
// that harness it checks every request against the contracts, and replies
// through sessionReply check JSON answers too. The sandbox detail is
// answered here; a sandbox access token mint (a toolbox request may need one
// first) is answered with a short-lived token, so the tests hold whether or
// not the CLI mints one. Every other request goes to handle.
func sessionTestServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	loadContracts(t)
	serverURL := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		validateRequestAgainstContract(t, r, body)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes/sbx":
			sessionReply(t, w, r, http.StatusOK, strings.ReplaceAll(toolboxSandboxDetailFixture("sbx", "linux", "running"), "__SERVER__", serverURL))
		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/sbx/access-token":
			expires := time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)
			sessionReply(t, w, r, http.StatusCreated, `{"access_token":"session-test-token","token_type":"Bearer","expires_at":"`+expires+`","operations":["toolbox"],"ports":[]}`)
		default:
			handle(w, r, body)
		}
	}))
	serverURL = srv.URL
	t.Cleanup(srv.Close)
	return srv
}

// sessionReply writes a JSON answer after checking it against the contracts.
func sessionReply(t *testing.T, w http.ResponseWriter, r *http.Request, status int, body string) {
	validateAgainstContractRequest(t, r, status, []byte(body), "application/json")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// runSessionCLI runs the CLI against srv with a static API key, with the
// same environment isolation as runToolboxCLIWithOptions: no ambient
// DAYTONA_* setting reaches the run.
func runSessionCLI(t *testing.T, ctx context.Context, srv *httptest.Server, args ...string) (string, error) {
	t.Helper()
	toolboxEnvMu.Lock()
	defer toolboxEnvMu.Unlock()
	for _, key := range []string{"DAYTONA_API_URL", "DAYTONA_V2_API_URL", "DAYTONA_API_KEY", "DAYTONA_PROFILE", "DAYTONA_ORG", "DAYTONA_PROJECT", "DAYTONA_REGION", "DAYTONA_OIDC_CLIENT_ID", "DAYTONA_YES"} {
		t.Setenv(key, "")
	}
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
	stdout := &bytes.Buffer{}
	root := NewRoot(stdout, &bytes.Buffer{})
	root.SetArgs(append([]string{"--api-url", srv.URL, "--api-key", "k", "-o", "json"}, args...))
	err := root.ExecuteContext(ctx)
	return stdout.String(), err
}

// Interrupting `session run` interrupts the command (INT, then KILL after 1s),
// as `sandbox exec` does; the session itself is left alone.
func TestSessionRunForwardsAnInterruptToTheCommand(t *testing.T) {
	withEmptyStdin(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var signals atomic.Int32
	srv := sessionTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.Method + " " + r.URL.Path {
		case "POST /test-tools/sbx/processes":
			assert.JSONEq(t, `{"kind":"exec","sessionId":"s1","shellCommand":"sleep 123","stdin":"open"}`, string(body))
			sessionReply(t, w, r, http.StatusCreated, `{"id":"c1","state":"running","kind":"exec","sessionId":"s1","stdin":"open","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-11-29T00:00:00Z","logs":{"frames":[],"nextCursor":"c0","truncatedHead":false,"eof":false}}`)
		case "POST /test-tools/sbx/processes/c1/stdin":
			w.WriteHeader(http.StatusNoContent)
		case "GET /test-tools/sbx/processes/c1/logs":
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			cancel()
			<-r.Context().Done()
		case "POST /test-tools/sbx/processes/c1/signals":
			assert.JSONEq(t, `{"signal":"SIGINT","escalateAfterMs":1000,"escalateTo":"SIGKILL"}`, string(body))
			signals.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	_, err := runSessionCLI(t, ctx, srv, "sandbox", "session", "run", "sbx", "s1", "--", "sleep", "123")
	require.Equal(t, cerr.ExitInterrupted, cerr.ExitCode(err))
	require.Equal(t, int32(1), signals.Load())
}

// Off a terminal, `session delete` without --yes is refused before any
// request; the kind check runs before the confirmation, so a process that is
// not a session is still refused as such.
func TestSessionDeleteNeedsConfirmation(t *testing.T) {
	_, _, err := runToolboxCLI(t, []string{"sandbox", "session", "delete", "sbx", "s1"}, nil)
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Contains(t, err.Error(), "--yes")

	_, _, err = runToolboxCLI(t, []string{"sandbox", "session", "delete", "sbx", "p1", "--yes"}, []toolboxExpectedRequest{
		sessionSandboxDetail(),
		{method: http.MethodGet, path: "/test-tools/sbx/processes/p1", status: 200, auth: true, response: `{"id":"p1","kind":"exec","state":"running","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-11-29T00:00:00Z"}`},
	})
	require.Contains(t, err.Error(), "not a shell session")
}

// An interrupt that lands while the create request is in flight does not
// abandon the request: the process the toolbox created is printed, so its
// id is known, and the CLI then reports the interruption (exit 130).
func TestSessionCreateAndStartReportTheProcessCreatedDuringAnInterrupt(t *testing.T) {
	for _, args := range [][]string{
		{"sandbox", "session", "create", "sbx"},
		{"sandbox", "session", "start", "sbx", "s1", "--", "make"},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		srv := sessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			if r.Method != http.MethodPost || r.URL.Path != "/test-tools/sbx/processes" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			cancel()
			<-ctx.Done()
			sessionReply(t, w, r, http.StatusCreated, sessionRecord)
		})
		stdout, err := runSessionCLI(t, ctx, srv, args...)
		cancel()
		require.Equal(t, cerr.ExitInterrupted, cerr.ExitCode(err), args)
		require.Equal(t, "s1", requireJSONStdout(t, stdout)["id"], args)
	}
}

func TestSessionStateCompletes(t *testing.T) {
	for _, verb := range []string{"list", "commands"} {
		stdout := &bytes.Buffer{}
		root := NewRoot(stdout, &bytes.Buffer{})
		root.SetArgs([]string{"__complete", "sandbox", "session", verb, "sbx", "--state", ""})
		require.NoError(t, root.Execute())
		require.Equal(t, "running\nterminal\nall\n:4\n", stdout.String(), verb)
	}
}

// A create answer without a process id is an error, never a silent success
// with nothing printed. The answer breaks the contract on purpose, so only
// the request is checked against it.
func TestSessionCreateAndStartRefuseAnAnswerWithoutAnID(t *testing.T) {
	for _, args := range [][]string{
		{"sandbox", "session", "create", "sbx"},
		{"sandbox", "session", "start", "sbx", "s1", "--", "make"},
	} {
		srv := sessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			if r.Method != http.MethodPost || r.URL.Path != "/test-tools/sbx/processes" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"kind":"session","state":"running"}`)
		})
		stdout, err := runSessionCLI(t, t.Context(), srv, args...)
		require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err), args)
		require.Contains(t, err.Error(), "without a process id", args)
		require.Empty(t, stdout, args)
	}
}
