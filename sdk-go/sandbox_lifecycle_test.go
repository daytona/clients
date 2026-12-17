// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLifecycle_whenAccepted_waitsForTarget(t *testing.T) {
	for _, test := range []struct {
		action, status, query string
		call                  func(context.Context, *Sandbox) error
	}{
		{"start", "running", "wait", func(ctx context.Context, s *Sandbox) error { return s.Start(ctx, nil) }},
		{"stop", "stopped", "wait", func(ctx context.Context, s *Sandbox) error { return s.Stop(ctx, nil) }},
		{"pause", "paused", "wait", func(ctx context.Context, s *Sandbox) error { return s.Pause(ctx, nil) }},
		{"resume", "running", "wait", func(ctx context.Context, s *Sandbox) error { return s.Resume(ctx, nil) }},
		{"", "deleted", "wait_exact", func(ctx context.Context, s *Sandbox) error { return s.Delete(ctx, nil) }},
	} {
		t.Run(test.action, func(t *testing.T) {
			// Given: class/persistence never prevent a lifecycle request.
			detail := sandboxFixture("sbx")
			detail["status"], detail["class"], detail["persistent"] = test.status, "future", false
			route := "POST /sandboxes/sbx/" + test.action
			if test.action == "" {
				route = "DELETE /sandboxes/sbx"
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				route:                jsonHandler(t, map[string]string{}),
				"GET /sandboxes/sbx": jsonHandler(t, detail),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			// When
			err = test.call(t.Context(), sandbox)
			// Then
			require.NoError(t, err)
			require.Equal(t, sandboxState(test.status), sandbox.State())
			requests := fake.requests()
			require.Len(t, requests, 2)
			require.Equal(t, test.status, requests[1].Query.Get(test.query))
			require.Equal(t, "30000", requests[1].Query.Get("timeout_ms"))
		})
	}
}

func TestLifecycleByID_whenNoWait_sendsOnlyAction(t *testing.T) {
	for _, verb := range []string{"start", "stop", "pause", "resume", "delete"} {
		t.Run(verb, func(t *testing.T) {
			// Given
			path, method := "/sandboxes/a%2Fb/"+verb, http.MethodPost
			if verb == "delete" {
				path, method = "/sandboxes/a%2Fb", http.MethodDelete
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				method + " " + path: jsonHandler(t, map[string]string{}),
			})
			client := newTestClient(t, fake.Server)
			calls := map[string]func(context.Context, string, *LifecycleWaitOptions) error{
				"start": client.Start, "stop": client.Stop, "pause": client.Pause, "resume": client.Resume, "delete": client.Delete,
			}
			// When
			err := calls[verb](t.Context(), "a/b", &LifecycleWaitOptions{Timeout: NoWait})
			// Then
			require.NoError(t, err)
			require.Len(t, fake.requests(), 1)
			require.Equal(t, path, fake.requests()[0].Path)
		})
	}
}

func TestLifecycle_whenInvalid_rejectsBeforeRequests(t *testing.T) {
	for _, id := range []string{"", "..", "sbx"} {
		t.Run(id, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, nil)
			client := newTestClient(t, fake.Server)
			for _, call := range []func(context.Context, string, *LifecycleWaitOptions) error{
				client.Start, client.Stop, client.Pause, client.Resume, client.Delete,
			} {
				// When
				err := call(t.Context(), id, &LifecycleWaitOptions{Timeout: NoTimeout})
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
			}
			require.Empty(t, fake.requests())
		})
	}
}

func TestDelete_whenWaitReturnsNotFound_completes(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"DELETE /sandboxes/sbx": jsonHandler(t, map[string]string{}),
		"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Delete(t.Context(), nil)
	// Then
	require.NoError(t, err)
	require.Equal(t, SandboxStateDestroyed, sandbox.State())
	require.Equal(t, "deleted", sandbox.Info().RawState)
}

func TestStart_whenCachedStateDiffers_postsBeforeObservingCompletion(t *testing.T) {
	for _, state := range []SandboxState{
		SandboxStatePaused, SandboxStateStopped, SandboxStateStarted, SandboxStateStarting,
		SandboxStateStopping, SandboxStatePausing, SandboxStateQueued, SandboxStateCreating,
	} {
		t.Run(string(state), func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx":        jsonHandler(t, sandboxFixture("sbx")),
				"POST /sandboxes/sbx/start": jsonHandler(t, map[string]string{}),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			sandbox.info.State = state
			// When
			err = sandbox.Start(t.Context(), nil)
			// Then
			require.NoError(t, err)
			requests := fake.requests()
			require.Len(t, requests, 2)
			require.Equal(t, http.MethodPost, requests[0].Method)
			require.Equal(t, "/sandboxes/sbx/start", requests[0].Path)
			require.Equal(t, http.MethodGet, requests[1].Method)
			require.Equal(t, "running", requests[1].Query.Get("wait"))
		})
	}
}

func TestLifecycle_whenTransitionFails_preservesRawReason(t *testing.T) {
	for _, test := range []struct{ verb, status string }{
		{"stop", "failed"}, {"pause", "running"}, {"resume", "stopped"}, {"delete", "lost"},
	} {
		t.Run(test.verb, func(t *testing.T) {
			// Given
			detail := sandboxFixture("sbx")
			detail["status"], detail["error"] = test.status, "transition failed"
			route := "POST /sandboxes/sbx/" + test.verb
			if test.verb == "delete" {
				route = "DELETE /sandboxes/sbx"
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				route: jsonHandler(t, map[string]string{}), "GET /sandboxes/sbx": jsonHandler(t, detail),
			})
			client := newTestClient(t, fake.Server)
			call := map[string]func(context.Context, string, *LifecycleWaitOptions) error{
				"stop": client.Stop, "pause": client.Pause, "resume": client.Resume, "delete": client.Delete,
			}[test.verb]
			// When
			err := call(t.Context(), "sbx", nil)
			// Then
			var terminal *SandboxTerminalStateError
			require.ErrorAs(t, err, &terminal)
			require.Equal(t, test.status, terminal.RawState)
			require.Equal(t, "transition failed", terminal.Reason)
			require.ErrorIs(t, err, ErrConflict)
		})
	}
}

func TestLifecycle_whenTransitionFails_namesTheOperation(t *testing.T) {
	for _, verb := range []string{"start", "stop", "pause", "resume", "restart", "delete", "wait"} {
		t.Run(verb, func(t *testing.T) {
			// Given: every read shows the sandbox failed.
			detail := sandboxFixture("sbx")
			detail["status"], detail["error"] = "failed", "the host failed"
			routes := map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)}
			switch verb {
			case "delete":
				routes["DELETE /sandboxes/sbx"] = jsonHandler(t, map[string]string{})
			case "wait":
				// No request: the state read decides.
			case "restart":
				routes["POST /sandboxes/sbx/restart"] = jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"})
			default:
				routes["POST /sandboxes/sbx/"+verb] = jsonHandler(t, map[string]string{})
			}
			fake := newFakeServer(t, routes)
			client := newTestClient(t, fake.Server)
			sandbox, err := client.lifecycleSandbox("sbx")
			require.NoError(t, err)
			call := map[string]func() error{
				"start":   func() error { return sandbox.Start(t.Context(), nil) },
				"stop":    func() error { return sandbox.Stop(t.Context(), nil) },
				"pause":   func() error { return sandbox.Pause(t.Context(), nil) },
				"resume":  func() error { return sandbox.Resume(t.Context(), nil) },
				"restart": func() error { return sandbox.Restart(t.Context(), nil) },
				"delete":  func() error { return sandbox.Delete(t.Context(), nil) },
				"wait":    func() error { return sandbox.Wait(t.Context(), nil) },
			}[verb]
			// When
			err = call()
			// Then
			var terminal *SandboxTerminalStateError
			require.ErrorAs(t, err, &terminal)
			require.Equal(t, verb, terminal.Operation)
			require.Equal(t, "sbx", terminal.SandboxID)
			require.Equal(t, SandboxStateError, terminal.State)
			require.Equal(t, "daytona: "+verb+" did not complete: sandbox sbx is error: the host failed (CONFLICT, HTTP 409)",
				err.Error())
			require.ErrorIs(t, err, ErrConflict)
		})
	}
}
