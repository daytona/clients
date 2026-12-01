// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestSandboxArtifactCommands_retryOnlyTransitionRefusals(t *testing.T) {
	id := "11111111-1111-1111-1111-111111111111"
	createdID := "22222222-2222-2222-2222-222222222222"
	for _, operation := range []struct {
		name, suffix, body, response string
		args                         []string
	}{
		{"fork", "fork", `{"name":"copy"}`, `{"toolbox_proxy_url":"https://proxy.example/test-tools","forked_from":"` + id + `","id":"` + createdID + `","status":"pending"}`, []string{"sandbox", "fork", id, "--name", "copy"}},
		{"capture", "images", `{"name":"copy"}`, `{"id":"` + createdID + `","status":"pending"}`, []string{"image", "capture", id, "--name", "copy"}},
		{"snapshot", "snapshots", `{"name":"copy"}`, `{"id":"` + createdID + `","status":"pending"}`, []string{"snapshot", "create", id, "--name", "copy"}},
	} {
		t.Run(operation.name, func(t *testing.T) {
			for _, code := range []string{"SANDBOX_TRANSITION_IN_PROGRESS", "CONFLICT"} {
				t.Run(code, func(t *testing.T) {
					// Given
					path := "/sandboxes/" + id + "/" + operation.suffix
					requests := []expectedRequest{
						{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "running")},
						{method: http.MethodPost, path: path, status: 409, bodyJSON: operation.body, response: `{"code":"` + code + `","message":"settling","source":"DAYTONA_API","retry_after_seconds":1}`},
					}
					if code == "SANDBOX_TRANSITION_IN_PROGRESS" {
						requests = append(requests, expectedRequest{method: http.MethodPost, path: path, status: 202, bodyJSON: operation.body, response: operation.response})
						if operation.name == "fork" {
							requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + createdID, status: 200, response: sandboxDetailFixture(createdID, "linux", "pending")})
						}
					}
					// When
					stdout, _, err := runCLIWithOptions(t, runCLIOptions{contextTimeout: 5 * time.Second}, append(operation.args, "--no-wait"), requests)
					// Then
					if code == "SANDBOX_TRANSITION_IN_PROGRESS" {
						require.NoError(t, err)
						require.Equal(t, createdID, requireJSONStdout(t, stdout)["id"])
					} else {
						var refusal *api.APIError
						require.ErrorAs(t, err, &refusal)
						require.Equal(t, "CONFLICT", refusal.Code)
					}
				})
			}
		})
	}
}

func TestSandboxFork_waitsForRunning_whenSourceFinishesStartingDuringRetry(t *testing.T) {
	for _, class := range []string{"linux", "macos"} {
		t.Run(class, func(t *testing.T) {
			// Given: booting is the API's starting state.
			id := "11111111-1111-1111-1111-111111111111"
			fork := "22222222-2222-2222-2222-222222222222"
			// When
			stdout, _, err := runCLIWithOptions(t, runCLIOptions{contextTimeout: 5 * time.Second}, []string{"sandbox", "fork", id, "--name", "copy"}, []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, class, "booting")},
				{method: http.MethodPost, path: "/sandboxes/" + id + "/fork", status: 409, bodyJSON: `{"name":"copy"}`, response: `{"code":"SANDBOX_TRANSITION_IN_PROGRESS","message":"settling","source":"DAYTONA_API","retry_after_seconds":1}`},
				{method: http.MethodPost, path: "/sandboxes/" + id + "/fork", status: 202, bodyJSON: `{"name":"copy"}`, response: `{"toolbox_proxy_url":"https://proxy.example/test-tools","forked_from":"` + id + `","id":"` + fork + `","status":"pending"}`},
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, class, "running")},
				{method: http.MethodGet, path: "/sandboxes/" + fork, query: "wait=running&timeout_ms=55000", status: 200, response: sandboxDetailFixture(fork, class, "running")},
			})
			// Then
			require.NoError(t, err)
			result := requireJSONStdout(t, stdout)
			require.Equal(t, fork, result["id"])
			require.Equal(t, "running", result["status"])
		})
	}
}

func TestSandboxFork_reportsAcceptedID_whenSourceRefreshFailsAfterRetry(t *testing.T) {
	// Given
	id := "11111111-1111-1111-1111-111111111111"
	fork := "22222222-2222-2222-2222-222222222222"
	// When
	_, _, err := runCLIWithOptions(t, runCLIOptions{contextTimeout: 5 * time.Second}, []string{"sandbox", "fork", id, "--name", "copy"}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "booting")},
		{method: http.MethodPost, path: "/sandboxes/" + id + "/fork", status: 409, bodyJSON: `{"name":"copy"}`, response: `{"code":"SANDBOX_TRANSITION_IN_PROGRESS","message":"settling","source":"DAYTONA_API","retry_after_seconds":1}`},
		{method: http.MethodPost, path: "/sandboxes/" + id + "/fork", status: 202, bodyJSON: `{"name":"copy"}`, response: `{"toolbox_proxy_url":"https://proxy.example/test-tools","forked_from":"` + id + `","id":"` + fork + `","status":"pending"}`},
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 403, response: `{"code":"FORBIDDEN","message":"cannot read source","source":"DAYTONA_API"}`},
	})
	// Then
	require.Equal(t, cerr.ExitForbidden, cerr.ExitCode(err))
	require.ErrorContains(t, err, "sandbox "+fork+" was created, but")
	var refusal *api.APIError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, "FORBIDDEN", refusal.Code)
}

func TestArtifactDeleteCommands_retryOnlyTransitionRefusals(t *testing.T) {
	for _, resource := range []struct{ command, path string }{{"image", "images"}, {"snapshot", "snapshots"}} {
		t.Run(resource.command, func(t *testing.T) {
			for _, code := range []string{"SANDBOX_TRANSITION_IN_PROGRESS", "CONFLICT"} {
				t.Run(code, func(t *testing.T) {
					// Given a delete refused once with the code.
					path := "/" + resource.path + "/artifact"
					requests := []expectedRequest{{
						method: http.MethodDelete, path: path, status: 409,
						response: `{"code":"` + code + `","message":"in use","source":"DAYTONA_API","retry_after_seconds":1}`,
						// The contract does not declare the transition code on these deletes yet.
						skipResponseContract: code == "SANDBOX_TRANSITION_IN_PROGRESS",
					}}
					if code == "SANDBOX_TRANSITION_IN_PROGRESS" {
						requests = append(requests, expectedRequest{method: http.MethodDelete, path: path, status: 204})
					}
					// When deleting it.
					stdout, _, err := runCLIWithOptions(t, runCLIOptions{contextTimeout: 5 * time.Second}, []string{resource.command, "delete", "artifact", "--yes"}, requests)
					// Then only the transition refusal is retried.
					if code == "SANDBOX_TRANSITION_IN_PROGRESS" {
						require.NoError(t, err)
						require.Equal(t, map[string]any{"ref": "artifact", "deleted": true}, requireJSONStdout(t, stdout))
					} else {
						var refusal *api.APIError
						require.ErrorAs(t, err, &refusal)
						require.Equal(t, "CONFLICT", refusal.Code)
					}
				})
			}
		})
	}
}
