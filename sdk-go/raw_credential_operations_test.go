// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRawCredentialWarningCreateVariants(t *testing.T) {
	for _, operation := range []string{"linux", "macos", "build"} {
		t.Run(operation, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes":       jsonHandler(t, map[string]string{"id": "created", "status": "running"}),
				"POST /sandboxes/macos": jsonHandler(t, map[string]string{"id": "created", "status": "running"}),
				"POST /images":          jsonHandler(t, map[string]string{"id": "img-build"}),
				"GET /images/img-build": jsonHandler(t, buildImageFixture("ready")),
			})
			var logged bytes.Buffer
			client := newTestClient(t, fake.Server, WithLogger(slog.New(slog.NewJSONHandler(&logged, nil))))
			env := map[string]string{
				"ACME_API_KEY": "opaque-synthetic",
				"CUSTOM_" + strings.Join([]string{"sk", "ant", "private-name"}, "-"): "ghp_" + strings.Repeat("a", 24),
			}
			before := maps.Clone(env)
			for range 2 {
				var sandbox *Sandbox
				var err error
				switch operation {
				case "linux":
					sandbox, err = client.Create(t.Context(), "image", &CreateOptions{Env: env, Secrets: []string{"ACME_API_KEY"}})
				case "macos":
					sandbox, err = client.CreateMacOS(t.Context(), "image", &CreateMacOSOptions{Env: env, Secrets: []string{"ACME_API_KEY"}})
				case "build":
					sandbox, err = client.CreateFromBuild(t.Context(), NewImageBuilder("alpine"), &CreateFromBuildOptions{
						CreateOptions: CreateOptions{Env: env, Secrets: []string{"ACME_API_KEY"}},
					})
				}
				require.NoError(t, err)
				require.Equal(t, "created", sandbox.ID())
			}
			requireRawCredentialWarnings(t, logged.String(), 2)
			require.Equal(t, before, env)
			creates := 0
			for _, request := range fake.requests() {
				if !strings.HasPrefix(request.Path, "/sandboxes") {
					continue
				}
				creates++
				var body struct {
					Env     map[string]string `json:"env"`
					Secrets []string          `json:"secrets"`
				}
				require.NoError(t, json.Unmarshal(request.Body, &body))
				require.Equal(t, before, body.Env)
				require.Equal(t, []string{"ACME_API_KEY"}, body.Secrets)
			}
			require.Equal(t, 2, creates)
			expectedRequests := 2
			if operation == "build" {
				expectedRequests = 6
			}
			require.Len(t, fake.requests(), expectedRequests)
		})
	}
}

func TestRawCredentialWarningProcessVariants(t *testing.T) {
	for _, operation := range []string{"start", "start args", "exec", "exec args", "stream exec", "session", "pty", "context", "code", "isolated code", "stream code", "update"} {
		t.Run(operation, func(t *testing.T) {
			info := processFixture("p")
			info["state"], info["reason"], info["exitCode"] = "terminal", "exited", 0
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /processes":         jsonHandler(t, info),
				"POST /sessions":          jsonHandler(t, map[string]string{"id": "chosen", "kernel": "python"}),
				"DELETE /sessions/chosen": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
				"POST /env":               func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
				"GET /processes/p/wait":   jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 0}),
				"GET /processes/p/logs": func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("follow") == "true" {
						interpreterSSE(t, w, "event: eof\nid: 0\ndata: {}\n\n")
						return
					}
					writeJSON(t, w, interpreterEmptyLogs())
				},
			})
			var logged bytes.Buffer
			sandbox := rawCredentialTestSandbox(t, fake, slog.New(slog.NewJSONHandler(&logged, nil)))
			env := map[string]string{
				"DATABASE_PASSWORD": "opaque-synthetic",
				"CUSTOM":            "ghp_" + strings.Repeat("a", 24),
			}
			before := maps.Clone(env)
			var err error
			switch operation {
			case "start":
				_, err = sandbox.Process().Start(t.Context(), "true", &ProcessStartOptions{Env: env})
			case "start args":
				_, err = sandbox.Process().StartArgs(t.Context(), []string{"true"}, &ProcessStartOptions{Env: env})
			case "exec":
				_, err = sandbox.Exec(t.Context(), "true", &ExecOptions{Env: env})
			case "exec args":
				_, err = sandbox.ExecArgs(t.Context(), []string{"true"}, &ExecOptions{Env: env})
			case "stream exec":
				_, err = sandbox.Exec(t.Context(), "true", &ExecOptions{Env: env, Stdout: io.Discard})
			case "session":
				_, err = sandbox.Process().CreateSession(t.Context(), &CreateSessionOptions{Env: env})
			case "pty":
				_, err = sandbox.PTY().Start(t.Context(), "", &PTYOptions{Env: env})
			case "context":
				_, err = sandbox.Interpreter().CreateContext(t.Context(), "python", &CreateInterpreterContextOptions{Env: env})
			case "code", "isolated code", "stream code":
				options := &RunCodeOptions{Env: env, Isolated: operation == "isolated code"}
				if operation == "stream code" {
					options.Stdout = io.Discard
				}
				_, err = sandbox.RunCode(t.Context(), "1", options)
			case "update":
				err = sandbox.UpdateEnv(t.Context(), env, nil)
			}
			require.NoError(t, err)
			requireRawCredentialWarnings(t, logged.String(), 1)
			require.Equal(t, before, env)
			if operation == "pty" {
				before["TERM"] = "xterm-256color"
			}
			var body struct{ Env map[string]string }
			require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
			require.Equal(t, before, body.Env)
		})
	}
}

func TestRawCredentialWarningDoesNotScanCommandSource(t *testing.T) {
	info := processFixture("p")
	fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /processes": jsonHandler(t, info)})
	var logged bytes.Buffer
	sandbox := rawCredentialTestSandbox(t, fake, slog.New(slog.NewJSONHandler(&logged, nil)))
	command := "echo " + strings.Join([]string{"sk", "ant", "synthetic"}, "-")
	_, err := sandbox.Process().Start(t.Context(), command, nil)
	require.NoError(t, err)
	requireRawCredentialWarnings(t, logged.String(), 0)
}
