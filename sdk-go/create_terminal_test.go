// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func terminalCreateCases() []createTestCase {
	return append(createTestCases(),
		createTestCase{
			name: "gpu", path: "/sandboxes/gpu",
			call: func(ctx context.Context, client *Client, opts *CreateFromSnapshotOptions) (*Sandbox, error) {
				return client.CreateGPU(ctx, "img_source", &CreateGPUOptions{Wait: opts.Wait, IdempotencyKey: opts.IdempotencyKey})
			},
		},
		createTestCase{
			name: "build", path: "/sandboxes",
			call: func(ctx context.Context, client *Client, opts *CreateFromSnapshotOptions) (*Sandbox, error) {
				return client.CreateFromBuild(ctx, NewImageBuilder("alpine"), &CreateFromBuildOptions{
					CreateOptions: CreateOptions{Wait: opts.Wait, IdempotencyKey: opts.IdempotencyKey},
				})
			},
		},
	)
}

func terminalCreateRoutes(t *testing.T, route createTestCase, response map[string]any) map[string]http.HandlerFunc {
	t.Helper()
	return map[string]http.HandlerFunc{
		"POST " + route.path:    jsonHandler(t, response),
		"POST /images":          jsonHandler(t, map[string]string{"id": "img-build"}),
		"GET /images/img-build": jsonHandler(t, buildImageFixture("ready")),
	}
}

func TestCreate_whenResponseIsTerminal_returnsErrorAndAcceptedHandle(t *testing.T) {
	for _, route := range terminalCreateCases() {
		for _, status := range []string{"failed", "lost", "deleting", "deleted"} {
			for _, wait := range []time.Duration{NoWait, time.Minute} {
				for _, reason := range []string{"provisioning failed", ""} {
					t.Run(route.name+"/"+status+"/"+wait.String()+"/"+reason, func(t *testing.T) {
						// Given a terminal accepted response whose hold spent the budget.
						response := map[string]any{
							"id": "created", "status": status, "error": reason, "wait_cap_seconds": 60,
						}
						if reason == "" {
							delete(response, "error")
						}
						fake := newFakeServer(t, terminalCreateRoutes(t, route, response))
						client := newTestClient(t, fake.Server)
						// When creating with or without a wait.
						sandbox, err := route.call(t.Context(), client, &CreateFromSnapshotOptions{Wait: wait})
						// Then the error retains the failure and the caller owns the sandbox.
						require.NotNil(t, sandbox)
						require.Equal(t, "created", sandbox.ID())
						require.Equal(t, reason, sandbox.Info().Error)
						var terminal *SandboxTerminalStateError
						require.ErrorAs(t, err, &terminal)
						require.Equal(t, "created", terminal.SandboxID)
						require.Equal(t, "create", terminal.Operation)
						require.Equal(t, sandboxState(status), terminal.State)
						require.Equal(t, status, terminal.RawState)
						require.Equal(t, reason, terminal.Reason)
						require.ErrorIs(t, err, ErrConflict)
						require.Equal(t, SourceSDK, terminal.SDKError.Source)
						for _, request := range fake.requests() {
							require.NotEqual(t, "/sandboxes/created", request.Path)
						}
					})
				}
			}
		}
	}
}

func TestCreate_whenWaitFindsTerminalState_returnsErrorAndAcceptedHandle(t *testing.T) {
	for _, route := range terminalCreateCases() {
		for _, status := range []string{"failed", "lost", "deleting", "deleted", "missing"} {
			for _, stream := range []bool{false, true} {
				t.Run(route.name+"/"+status+"/"+strconv.FormatBool(stream), func(t *testing.T) {
					// Given an accepted create followed by a terminal read or confirmed event.
					routes := terminalCreateRoutes(t, route, map[string]any{"id": "created", "status": "queued"})
					routes["GET /sandboxes/created"] = func(w http.ResponseWriter, _ *http.Request) {
						if status == "missing" {
							w.WriteHeader(http.StatusNotFound)
							return
						}
						detail := sandboxFixture("created")
						detail["status"], detail["error"] = status, "wait failure"
						writeJSON(t, w, detail)
					}
					fake := newFakeServer(t, routes)
					client := newTestClient(t, fake.Server)
					if stream {
						observation := stateObservation{State: sandboxState(status), RawState: status, Reason: "event failure"}
						if status == "missing" {
							observation = stateObservation{NotFound: true}
						}
						client.stateSource = eventSource(observation)
					}
					// When waiting for readiness.
					sandbox, err := route.call(t.Context(), client, &CreateFromSnapshotOptions{Wait: time.Minute})
					// Then every create surfaces terminal failure without losing its handle.
					require.NotNil(t, sandbox)
					require.Equal(t, "created", sandbox.ID())
					var terminal *SandboxTerminalStateError
					require.ErrorAs(t, err, &terminal)
					require.Equal(t, "create", terminal.Operation)
					require.Equal(t, "created", terminal.SandboxID)
					require.ErrorIs(t, err, ErrConflict)
					if status == "missing" {
						require.Equal(t, SandboxStateDestroyed, terminal.State)
						require.Empty(t, terminal.RawState)
						require.Empty(t, terminal.Reason)
					} else {
						require.Equal(t, sandboxState(status), terminal.State)
						require.Equal(t, status, terminal.RawState)
						require.Equal(t, "wait failure", terminal.Reason)
					}
				})
			}
		}
	}
}

func TestCreate_whenQueuedAndWaitSkipped_returnsHandleWithoutError(t *testing.T) {
	for _, route := range terminalCreateCases() {
		for _, wait := range []time.Duration{NoWait, time.Minute} {
			t.Run(route.name+"/"+wait.String(), func(t *testing.T) {
				// Given the accepted sandbox is still queued after the server hold.
				fake := newFakeServer(t, terminalCreateRoutes(t, route, map[string]any{
					"id": "created", "status": "queued", "wait_cap_seconds": 60,
				}))
				client := newTestClient(t, fake.Server)
				// When there is no remaining wait.
				sandbox, err := route.call(t.Context(), client, &CreateFromSnapshotOptions{Wait: wait})
				// Then queued is not a create failure, and no sandbox read is needed.
				require.NoError(t, err)
				require.Equal(t, "created", sandbox.ID())
				require.Equal(t, SandboxStateQueued, sandbox.State())
				for _, request := range fake.requests() {
					require.NotEqual(t, "/sandboxes/created", request.Path)
				}
			})
		}
	}
}

func TestCreate_whenWaitReadFails_returnsQueuedHandleWithoutError(t *testing.T) {
	for _, route := range terminalCreateCases() {
		for _, status := range []int{400, 401, 403, 408, 501} {
			t.Run(route.name+"/"+http.StatusText(status), func(t *testing.T) {
				// Given an accepted create followed by a definitive SDK read error.
				routes := terminalCreateRoutes(t, route, map[string]any{"id": "created", "status": "queued"})
				routes["GET /sandboxes/created"] = func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(status)
				}
				fake := newFakeServer(t, routes)
				client := newTestClient(t, fake.Server)
				// When waiting for the accepted sandbox.
				sandbox, err := route.call(t.Context(), client, &CreateFromSnapshotOptions{Wait: time.Minute})
				// Then only terminal sandbox failures change create's prior error rules.
				require.NoError(t, err)
				require.Equal(t, "created", sandbox.ID())
				require.Equal(t, SandboxStateQueued, sandbox.State())
			})
		}
	}
}
