// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestExec_whenDefaultHomeIsMissingRepairsOnlyWithFSGrant(t *testing.T) {
	for _, fs := range []bool{true, false} {
		t.Run(map[bool]string{true: "both grants", false: "exec only"}[fs], func(t *testing.T) {
			// Given
			fixture := newExecFixture(t)
			fixture.env.Grant.FS = fs
			fixture.daemon.SetInfo(sandboxtest.Info{WorkDir: "/root", UserHomeDir: "/home/new"})
			created := captureExec(t, fixture.daemon)
			// When
			result := fixture.run(t.Context(), execToolInput{Command: "pwd"})
			// Then
			require.Equal(t, !fs, result.Tool.IsError, fileResultText(t, result))
			require.True(t, result.Delivered)
			folders := 0
			for _, request := range fixture.daemon.Requests() {
				if request.Path == "/files/folder" {
					folders++
					require.Equal(t, "/home/new", request.Query.Get("path"))
				}
			}
			first := <-created
			if fs {
				second := <-created
				require.Equal(t, first.Name, second.Name)
				require.Equal(t, first.Cwd, second.Cwd)
				require.Equal(t, 1, folders)
			} else {
				require.Zero(t, folders)
				require.Empty(t, created)
				require.Equal(t, "BAD_REQUEST", result.Code)
			}
		})
	}
}

func TestExec_whenExplicitCwdIsMissingNeverRepairs(t *testing.T) {
	for _, cwd := range []string{"/missing", "missing"} {
		t.Run(cwd, func(t *testing.T) {
			// Given
			fixture := newExecFixture(t)
			created := captureExec(t, fixture.daemon)
			// When
			result := fixture.run(t.Context(), execToolInput{Command: "pwd", Cwd: cwd})
			// Then
			require.True(t, result.Tool.IsError)
			require.Len(t, created, 1)
			for _, request := range fixture.daemon.Requests() {
				require.NotEqual(t, "/files/folder", request.Path)
			}
		})
	}
}

func TestExec_whenStartupRefusalDoesNotIdentifyDefaultCwdNeverRetries(t *testing.T) {
	for _, tc := range []struct {
		code, message string
		status        int
	}{
		{"PROCESS_START_FAILED", "shell does not exist", 400},
		{"PROCESS_START_FAILED", `cwd "/other" does not exist`, 400},
		{"BAD_REQUEST", `cwd "/workspace" does not exist`, 400},
		{"PROCESS_START_FAILED", `cwd "/workspace" does not exist`, 500},
	} {
		t.Run(tc.message+tc.code, func(t *testing.T) {
			// Given
			fixture := newExecFixture(t)
			created := captureExec(t, fixture.daemon)
			fixture.daemon.Handle("POST /processes", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "message": tc.message}))
			})
			// When
			result := fixture.run(t.Context(), execToolInput{Command: "pwd"})
			// Then
			require.True(t, result.Tool.IsError)
			require.Len(t, created, 1)
			for _, request := range fixture.daemon.Requests() {
				require.NotEqual(t, "/files/folder", request.Path)
			}
		})
	}
}

func TestExec_whenRetryAlsoRefusesStopsAfterSecondCreate(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	created := captureExec(t, fixture.daemon)
	fixture.daemon.Handle("POST /processes", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
			"code": "PROCESS_START_FAILED", "message": `cwd "/workspace" does not exist`,
		}))
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "pwd"})
	// Then
	require.True(t, result.Tool.IsError)
	require.Len(t, created, 2)
}

func TestExec_whenFolderCreationFailsNeverRetriesProcess(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	fixture.daemon.SetInfo(sandboxtest.Info{WorkDir: "/root", UserHomeDir: "/home/new"})
	created := captureExec(t, fixture.daemon)
	fixture.daemon.Handle("POST /files/folder", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
			"code": "FILE_ACCESS_DENIED", "message": "access denied",
		}))
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "pwd"})
	// Then
	require.Empty(t, result.Code, "daemon codes must not become trusted metadata")
	require.True(t, result.Tool.IsError)
	require.Contains(t, fileResultText(t, result), "FILE_ACCESS_DENIED:")
	require.Len(t, created, 1)
}

func TestExec_whenCreateDeliveryIsUnknownNeverRetries(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	fixture.daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
		if req.Method == http.MethodPost {
			return &sandboxtools.OutcomeError{Status: 502, Code: "BAD_GATEWAY", Delivery: sandboxtools.DeliveryUnknown}
		}
		return nil
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "perform-action"})
	// Then
	require.Equal(t, "BAD_GATEWAY", result.Code)
	require.True(t, result.Delivered)
	requests := fixture.daemon.Requests()
	require.Len(t, requests, 2)
	require.Equal(t, http.MethodPost, requests[1].Method)
}

func TestExec_whenSandboxIsStartingRunsWithoutWorkingDirectory(t *testing.T) {
	// Given: the quiet metadata read reports the sandbox as not running yet,
	// as on a proxy whose sandbox is still starting; the create request waits.
	fixture := newExecFixture(t)
	created := make(chan string, 1)
	fixture.daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/info":
			return &sandboxtools.OutcomeError{Status: 409, Code: "SANDBOX_NOT_RUNNING", Delivery: sandboxtools.NotDelivered}
		case req.Method == http.MethodPost && req.URL.Path == "/processes":
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			req.Body = io.NopCloser(bytes.NewReader(body))
			var process struct {
				Cwd string `json:"cwd"`
			}
			require.NoError(t, json.Unmarshal(body, &process))
			created <- process.Cwd
		}
		return nil
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "pwd"})
	// Then: the command runs in the daemon's default directory.
	require.False(t, result.Tool.IsError, fileResultText(t, result))
	require.Empty(t, <-created)
}

// quietInfoRefused refuses the quiet metadata read, as a proxy does for a
// sandbox that is still starting, and serves every other request.
type quietInfoRefused struct{ *sandboxtest.Daemon }

func (d quietInfoRefused) Do(ctx context.Context, req *http.Request, limit int64, opts sandboxtools.DoOptions) (*http.Response, error) {
	if opts.Quiet && req.URL.Path == "/info" {
		return nil, &sandboxtools.OutcomeError{Status: 409, Code: "SANDBOX_NOT_RUNNING", Delivery: sandboxtools.NotDelivered}
	}
	return d.Daemon.Do(ctx, req, limit, opts)
}

func TestExec_whenRelativeCwdRepeatsTheReadUsesItsActivity(t *testing.T) {
	// Given: the quiet read is refused and the repeated read finds a daemon
	// that counts running processes as activity.
	fixture := newExecFixture(t)
	fixture.daemon.PutFile("/workspace/sub/keep", nil)
	fixture.env.Daemon = quietInfoRefused{fixture.daemon}
	// When: a command is left running in a relative working directory.
	result := fixture.run(t.Context(), execToolInput{Command: "sleep 60", Cwd: "sub", WaitSeconds: 0})
	// Then: it ran there, and the result does not warn that only calls keep
	// the sandbox active.
	text := fileResultText(t, result)
	require.False(t, result.Tool.IsError, text)
	require.Contains(t, text, "status: running")
	require.NotContains(t, text, "Only your calls keep this sandbox active")
	for _, request := range fixture.daemon.Requests() {
		if request.Method == http.MethodPost && request.Path == "/processes" {
			return
		}
	}
	t.Fatal("no process was created")
}
