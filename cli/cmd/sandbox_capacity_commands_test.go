// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxCapacity_retriesSubmission_whenAPIRefusesCapacity(t *testing.T) {
	refusals := []struct {
		name     string
		status   int
		response string
	}{
		{"503", 503, `{"code":"FUTURE_CAPACITY_CODE","source":"DAYTONA_API","message":"busy"}`},
		{"429 overloaded", 429, `{"code":"OVERLOADED","source":"DAYTONA_API","message":"busy","retryAfterMs":1000}`},
	}
	for _, refusal := range refusals {
		for _, verb := range []string{"create", "start", "resume"} {
			t.Run(refusal.name+"/"+verb, func(t *testing.T) {
				// Given: a refusal followed by acceptance and a ready sandbox.
				id := "11111111-1111-1111-1111-111111111111"
				args := []string{"sandbox", verb, "--timeout", "4s"}
				path, body := "/sandboxes", `{"wait_seconds":5}`
				var requests []expectedRequest
				var key, firstBody string
				if verb == "create" {
					args = append(args, "--server-wait", "5s")
				} else {
					args = append(args, id)
					path, body = "/sandboxes/"+id+"/"+verb, ""
					requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "paused")})
				}
				accepted := `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"` + id + `","name":"box","status":"pending","region_id":"us","wait_cap_seconds":3}`
				if verb != "create" {
					accepted = wakeAck(id)
				}
				check := func(t *testing.T, r *http.Request, b []byte) {
					if verb == "create" {
						assert.NotEmpty(t, r.Header.Get("Idempotency-Key"))
						if key == "" {
							key, firstBody = r.Header.Get("Idempotency-Key"), string(b)
						} else {
							assert.Equal(t, key, r.Header.Get("Idempotency-Key"))
							assert.Equal(t, firstBody, string(b))
						}
					}
				}
				requests = append(requests,
					expectedRequest{method: http.MethodPost, path: path, bodyJSON: body, status: refusal.status, response: refusal.response, check: check},
					expectedRequest{method: http.MethodPost, path: path, bodyJSON: body, status: 202, response: accepted, check: check},
				)
				if verb == "create" {
					requests = append(requests, expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()})
				}
				requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "running"), check: func(t *testing.T, r *http.Request, _ []byte) {
					assert.Equal(t, "running", r.URL.Query().Get("wait"))
					ms, err := strconv.Atoi(r.URL.Query().Get("timeout_ms"))
					assert.NoError(t, err)
					assert.Positive(t, ms)
					assert.LessOrEqual(t, ms, 3000, "readiness must share the retry budget")
				}})
				// When
				stdout, stderr, err := runCLIWithOptions(t, runCLIOptions{contextTimeout: 6 * time.Second}, args, requests)
				// Then
				require.NoError(t, err)
				require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
				require.Empty(t, stderr)
			})
		}
	}
}

func TestSandboxCapacity_doesNotRetryLimitExceeded(t *testing.T) {
	for _, verb := range []string{"create", "start", "resume"} {
		t.Run(verb, func(t *testing.T) {
			// Given: an organization limit refusal, which needs a usage change, not a retry.
			id := "11111111-1111-1111-1111-111111111111"
			args := []string{"sandbox", verb, "--timeout", "4s"}
			path, body := "/sandboxes", `{}`
			var requests []expectedRequest
			if verb != "create" {
				args = append(args, id)
				path, body = "/sandboxes/"+id+"/"+verb, ""
				requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "paused")})
			}
			requests = append(requests, expectedRequest{method: http.MethodPost, path: path, bodyJSON: body, status: 429, response: `{"code":"LIMIT_EXCEEDED","source":"DAYTONA_API","message":"limit","limit":"max_concurrent_vms","current":1,"max":1}`})
			// When
			stdout, _, err := runCLI(t, args, requests)
			// Then: one POST, and the refusal is reported unchanged.
			require.Error(t, err)
			require.Empty(t, stdout)
			require.Equal(t, "LIMIT_EXCEEDED", cerr.DetailsOf(err).Code)
		})
	}
}

func TestSandboxCapacity_doesNotRetryOtherMutations(t *testing.T) {
	for _, verb := range []string{"stop", "pause", "restart", "create-from-snapshot"} {
		t.Run(verb, func(t *testing.T) {
			// Given
			args := []string{"sandbox", verb, ga2SandboxID}
			path, body := "/sandboxes/"+ga2SandboxID+"/"+verb, ""
			var requests []expectedRequest
			if verb == "create-from-snapshot" {
				args = []string{"sandbox", verb, "snap"}
				path, body = "/sandboxes/from-snapshot", `{"snapshot":"snap"}`
			} else {
				requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + ga2SandboxID, status: 200, response: sandboxDetailFixture(ga2SandboxID, "linux", "running")})
			}
			requests = append(requests, expectedRequest{method: http.MethodPost, path: path, bodyJSON: body, status: 503, response: `{"code":"OVERLOADED","source":"DAYTONA_API"}`})
			// When
			_, _, err := runCLI(t, args, requests)
			// Then
			require.Error(t, err)
			require.Equal(t, "OVERLOADED", cerr.DetailsOf(err).Code)
		})
	}
}

func TestSandboxCapacity_keepsReadinessBudget_whenNoRefusal(t *testing.T) {
	for _, verb := range []string{"create", "start", "resume"} {
		t.Run(verb, func(t *testing.T) {
			// Given: an accepted first attempt, with the original server hold.
			args := []string{"sandbox", verb, "--timeout", "4s"}
			path, body := "/sandboxes", `{"wait_seconds":5}`
			var requests []expectedRequest
			if verb == "create" {
				args = append(args, "--server-wait", "5s")
			} else {
				args = append(args, ga2SandboxID)
				path, body = "/sandboxes/"+ga2SandboxID+"/"+verb, ""
				requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + ga2SandboxID, status: 200, response: sandboxDetailFixture(ga2SandboxID, "linux", "paused")})
			}
			// An older server's acceptance, without the version fence: the
			// wait holds for the whole remaining budget.
			requests = append(requests, expectedRequest{method: http.MethodPost, path: path, bodyJSON: body, status: 202, response: ga2CreateAck, skipResponseContract: verb != "create"})
			if verb == "create" {
				requests = append(requests, expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()})
			}
			requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + ga2SandboxID, status: 200, response: sandboxDetailFixture(ga2SandboxID, "linux", "running"), check: func(t *testing.T, r *http.Request, _ []byte) {
				ms, err := strconv.Atoi(r.URL.Query().Get("timeout_ms"))
				assert.NoError(t, err)
				assert.Greater(t, ms, 3000, "the response's wait_cap_seconds must not reduce the CLI's existing readiness budget")
				assert.LessOrEqual(t, ms, 4000)
			}})
			// When
			stdout, _, err := runCLI(t, args, requests)
			// Then
			require.NoError(t, err)
			require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
		})
	}
}
