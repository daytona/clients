// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCreate_whenCancelledWithTerminalResult_preservesCancellationAndHandle(t *testing.T) {
	for _, route := range terminalCreateCases() {
		for _, phase := range []string{"response", "wait"} {
			t.Run(route.name+"/"+phase, func(t *testing.T) {
				// Given cancellation after reading an accepted response or a terminal wait read.
				status, wait := "failed", NoWait
				if phase == "wait" {
					status, wait = "queued", time.Minute
				}
				routes := terminalCreateRoutes(t, route, map[string]any{"id": "created", "status": status})
				detail := sandboxFixture("created")
				detail["status"] = "failed"
				routes["GET /sandboxes/created"] = jsonHandler(t, detail)
				fake := newFakeServer(t, routes)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				transport := waitRetryTransport(func(r *http.Request) (*http.Response, error) {
					response, err := http.DefaultTransport.RoundTrip(r)
					if err != nil {
						return nil, err
					}
					if (phase == "response" && r.Method == http.MethodPost && r.URL.Path == route.path) ||
						(phase == "wait" && r.URL.Path == "/sandboxes/batch-wait") {
						response.Body = createCancelBody{ReadCloser: response.Body, cancel: cancel}
					}
					return response, nil
				})
				client := newTestClient(t, fake.Server, WithHTTPClient(&http.Client{Transport: transport}))
				// When the caller ends the operation alongside the terminal result.
				sandbox, err := route.call(ctx, client, &CreateFromSnapshotOptions{Wait: wait})
				// Then cancellation wins without discarding the accepted resource.
				require.ErrorIs(t, err, context.Canceled)
				require.NotNil(t, sandbox)
				require.Equal(t, "created", sandbox.ID())
				var terminal *SandboxTerminalStateError
				require.NotErrorAs(t, err, &terminal)
			})
		}
	}
}

func TestCreate_whenQueuedWaitBudgetExpires_returnsHandleWithoutError(t *testing.T) {
	for _, route := range terminalCreateCases() {
		t.Run(route.name, func(t *testing.T) {
			// Given a queued sandbox and a remaining wait that expires during a read.
			routes := terminalCreateRoutes(t, route, map[string]any{
				"id": "created", "status": "queued", "wait_cap_seconds": 0.975,
			})
			routes["GET /sandboxes/created"] = func(_ http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
			}
			fake := newFakeServer(t, routes)
			client := newTestClient(t, fake.Server)
			// When the SDK wait budget, not the caller context, expires.
			sandbox, err := route.call(t.Context(), client, &CreateFromSnapshotOptions{Wait: time.Second})
			// Then timeout remains a non-error create outcome.
			require.NoError(t, err)
			require.Equal(t, "created", sandbox.ID())
			require.Equal(t, SandboxStateQueued, sandbox.State())
		})
	}
}

func TestCreate_whenSandboxDisappears_preservesKnownServerReason(t *testing.T) {
	// Given an accepted sandbox with a known diagnostic that is no longer found.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]string{
			"id": "created", "status": "queued", "error": "placement interrupted",
		}),
		"GET /sandboxes/created": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		},
	})
	client := newTestClient(t, fake.Server)
	// When the create wait finds the sandbox gone.
	sandbox, err := client.Create(t.Context(), "", nil)
	// Then the error preserves the known reason without inventing a final status.
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.NotNil(t, sandbox)
	require.Equal(t, "placement interrupted", terminal.Reason)
	require.Empty(t, terminal.RawState)
	require.Equal(t, SandboxStateDestroyed, terminal.State)
}
