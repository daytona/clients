// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type execToolInput struct {
	Command     string            `json:"command"`
	Cwd         string            `json:"cwd,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	WaitSeconds int               `json:"wait_seconds"`
	Background  bool              `json:"background,omitempty"`
}

type execFixture struct {
	t      *testing.T
	daemon *sandboxtest.Daemon
	state  *sandboxtools.State
	env    sandboxtools.Env
}

func newExecFixture(t *testing.T) *execFixture {
	t.Helper()
	daemon := sandboxtest.New(t)
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	t.Cleanup(state.Close)
	return &execFixture{
		t: t, daemon: daemon, state: state,
		env: sandboxtools.Env{
			SandboxID: "sandbox", Daemon: daemon, OS: sandboxtools.OSLinux,
			Grant: sandboxtools.Grant{Exec: true, FS: true}, Hold: sandboxtools.HoldOn,
		},
	}
}

func (f *execFixture) run(ctx context.Context, input execToolInput) sandboxtools.Result {
	f.t.Helper()
	raw, err := json.Marshal(input)
	require.NoError(f.t, err)
	result := sandboxtools.Run(ctx, f.state, f.env, "sandbox_exec", raw, nil)
	f.t.Cleanup(result.Release)
	return result
}

type observedExec struct {
	sandboxtest.Process
	Env map[string]string `json:"env"`
}

func captureExec(t *testing.T, daemon *sandboxtest.Daemon) <-chan observedExec {
	t.Helper()
	created := make(chan observedExec, 4)
	daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
		if req.Method == http.MethodPost && req.URL.Path == "/processes" {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.NoError(t, req.Body.Close())
			req.Body = io.NopCloser(bytes.NewReader(body))
			var process observedExec
			require.NoError(t, json.Unmarshal(body, &process))
			created <- process
		}
		return nil
	})
	return created
}

func execHeader(t *testing.T, result sandboxtools.Result) map[string]string {
	t.Helper()
	header := make(map[string]string)
	for line := range strings.SplitSeq(fileResultText(t, result), "\n") {
		key, value, found := strings.Cut(line, ": ")
		if found {
			header[key] = value
		}
	}
	return header
}

func TestExec_whenStartingCommandRetainsUniqueRecord(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	created := captureExec(t, fixture.daemon)
	input := execToolInput{Command: "printf result", Env: map[string]string{"ANSWER": "42"}}
	// When
	first := fixture.run(t.Context(), input)
	second := fixture.run(t.Context(), input)
	// Then
	require.False(t, first.Tool.IsError, fileResultText(t, first))
	require.False(t, second.Tool.IsError, fileResultText(t, second))
	one, two := <-created, <-created
	require.Regexp(t, `^mcp-[0-9a-f]{32}$`, one.Name)
	require.NotEqual(t, one.Name, two.Name)
	require.Equal(t, "until_cleanup", one.KeepLogs)
	require.Equal(t, "exec", one.Kind)
	require.Equal(t, input.Command, one.ShellCommand)
	require.Equal(t, input.Env, one.Env)
	require.Nil(t, one.TimeoutMS)
	require.True(t, first.Delivered)
	for _, request := range fixture.daemon.Requests() {
		if request.Method == http.MethodPost {
			require.Equal(t, "1", request.Query.Get("waitMs"))
			require.Equal(t, "base64", request.Query.Get("logs"))
		}
	}
	require.NotEmpty(t, execHeader(t, first)["process_id"])
}

func TestExec_whenCwdIsInvalidMakesNoRequest(t *testing.T) {
	for _, cwd := range []string{"/bad\npath", "/bad\u202epath", "/" + strings.Repeat("x", 4096)} {
		t.Run(cwd[:4], func(t *testing.T) {
			// Given
			fixture := newExecFixture(t)
			// When
			result := fixture.run(t.Context(), execToolInput{Command: "pwd", Cwd: cwd})
			// Then
			require.Equal(t, "BAD_REQUEST", result.Code)
			require.Empty(t, fixture.daemon.Requests())
		})
	}
}

func TestExec_whenSelectingCwdMatchesFileBase(t *testing.T) {
	for _, tc := range []struct {
		name          string
		os            sandboxtools.OS
		work, home    string
		cwd, expected string
	}{
		{"image workdir", sandboxtools.OSLinux, "/app", "/home/user", "", "/app"},
		{"root falls back home", sandboxtools.OSLinux, "/root", "/home/user", "", "/home/user"},
		{"slash falls back home", sandboxtools.OSLinux, "/", "/home/user", "", "/home/user"},
		{"mac home", sandboxtools.OSMacOS, "/launchd", "/Users/worker", "", "/Users/worker"},
		{"relative cwd", sandboxtools.OSLinux, "/app", "/root", "src", "/app/src"},
		{"explicit cwd", sandboxtools.OSLinux, "/app", "/root", "/other", "/other"},
		{"windows", sandboxtools.OSWindows, `C:\work`, `C:\Users\worker`, "", `C:\work`},
		{"windows relative", sandboxtools.OSWindows, `C:\work`, `C:\Users\worker`, "src", `C:\work\src`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fixture := newExecFixture(t)
			fixture.env.OS = tc.os
			fixture.daemon.SetInfo(sandboxtest.Info{WorkDir: tc.work, UserHomeDir: tc.home})
			fixture.daemon.PutFile(tc.expected+"/existing", []byte("ok"))
			created := captureExec(t, fixture.daemon)
			// When
			result := fixture.run(t.Context(), execToolInput{Command: "pwd", Cwd: tc.cwd})
			// Then
			require.False(t, result.Tool.IsError, fileResultText(t, result))
			require.Equal(t, tc.expected, (<-created).Cwd)
		})
	}
}

func TestExec_whenInfoHasNoUsableDirectoryUsesDaemonDefault(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	fixture.daemon.SetInfo(sandboxtest.Info{WorkDir: "relative", UserHomeDir: "/root"})
	created := captureExec(t, fixture.daemon)
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "pwd"})
	// Then
	require.False(t, result.Tool.IsError, fileResultText(t, result))
	require.Empty(t, (<-created).Cwd)
}

func TestExec_whenRelativeCwdHasNoBaseRefusesCreate(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	fixture.daemon.SetInfo(sandboxtest.Info{WorkDir: "/"})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "pwd", Cwd: "relative"})
	// Then
	require.Equal(t, "BAD_REQUEST", result.Code)
	for _, request := range fixture.daemon.Requests() {
		require.Equal(t, http.MethodGet, request.Method)
	}
}

func TestToolsAcceptIntegersWrittenAsDecimals(t *testing.T) {
	for _, tc := range []struct{ tool, raw string }{
		{"sandbox_exec", `{"command":"true","wait_seconds":0.0}`},
		{"sandbox_list_files", `{"path":"/","depth":1e0}`},
		{"sandbox_process_list", `{"limit":5.0}`},
		{"sandbox_process_logs", `{"process_id":"missing","wait_seconds":0.0}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			// Given: JSON Schema counts 0.0, 1e0 and 5.0 as integers.
			f := newExecFixture(t)
			// When
			result := sandboxtools.Run(t.Context(), f.state, f.env, tc.tool, json.RawMessage(tc.raw), nil)
			defer result.Release()
			// Then: the tool takes them; a daemon answer such as NOT_FOUND may follow.
			require.NotEqual(t, "BAD_REQUEST", result.Code, "%+v", result.Tool.Content)
		})
	}
}

func TestValueLimitIsReportedOnce(t *testing.T) {
	// Given: arguments with more values than the limit.
	f := newExecFixture(t)
	raw := `{"command":"true","env":{` + strings.TrimSuffix(strings.Repeat(`"K":"",`, 20000), ",") + `}}`
	// When
	result := sandboxtools.Run(t.Context(), f.state, f.env, "sandbox_exec", json.RawMessage(raw), nil)
	defer result.Release()
	// Then
	require.Equal(t, "BAD_REQUEST: arguments hold more than 16384 JSON values", fileResultText(t, result))
	require.Empty(t, f.daemon.Requests())
}

func TestExecSendsTheCommandWithoutHTMLEscaping(t *testing.T) {
	// Given: a command with HTML characters, which HTML escaping would write
	// as six bytes each.
	f := newExecFixture(t)
	bodies := make(chan []byte, 4)
	f.daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
		if req.Method == http.MethodPost && req.URL.Path == "/processes" {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			req.Body = io.NopCloser(bytes.NewReader(body))
			bodies <- body
		}
		return nil
	})
	// When
	f.run(t.Context(), execToolInput{Command: "test 1 -lt 2 && echo '<ok>'"})
	// Then
	body := <-bodies
	require.Contains(t, string(body), `test 1 -lt 2 && echo '<ok>'`)
	require.NotContains(t, string(body), `\u0026`)
}

func TestEditWithHTMLTextAllocatesAboutItsSize(t *testing.T) {
	// Given: an edit whose texts are 2 MiB of '<', which HTML escaping would
	// write as 12 MiB.
	f := newExecFixture(t)
	f.daemon.PutFile("/notes", []byte("short\n"))
	text := strings.Repeat("<", 1<<20)
	raw := json.RawMessage(`{"path":"/notes","old_text":"` + text + `","new_text":"` + text + `"}`)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	// When
	result := sandboxtools.Run(t.Context(), f.state, f.env, "sandbox_edit_file", raw, nil)
	runtime.ReadMemStats(&after)
	defer result.Release()
	// Then: the old text is not in the file, and the call allocated a small
	// multiple of its arguments.
	require.True(t, result.Tool.IsError)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(40<<20))
}
