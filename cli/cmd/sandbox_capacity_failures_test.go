// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxCapacity_submitsOnce_whenNoWaitOrDefinitiveFailure(t *testing.T) {
	for _, verb := range []string{"create", "start", "resume"} {
		for _, tc := range []struct {
			name   string
			noWait bool
			status int
			code   string
			exit   int
		}{
			{"no wait", true, 503, "FUTURE_CAPACITY_CODE", cerr.ExitFailure},
			{"limit", false, 429, "LIMIT_EXCEEDED", cerr.ExitConflict},
			{"uncertain failure", false, 500, "INTERNAL_ERROR", cerr.ExitFailure},
			{"conflict", false, 409, "CONFLICT", cerr.ExitConflict},
			{"budget too short", false, 429, "RATE_LIMITED", cerr.ExitFailure},
		} {
			t.Run(verb+"/"+tc.name, func(t *testing.T) {
				// Given: exactly one POST is permitted by the fake server.
				path := "/sandboxes"
				args := []string{"sandbox", verb}
				var requests []expectedRequest
				if verb != "create" {
					args = append(args, ga2SandboxID)
					path += "/" + ga2SandboxID + "/" + verb
					requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + ga2SandboxID, status: 200, response: sandboxDetailFixture(ga2SandboxID, "linux", "paused")})
				}
				if tc.noWait {
					args = append(args, "--no-wait")
				} else {
					args = append(args, "--timeout", "100ms")
				}
				requests = append(requests, expectedRequest{method: http.MethodPost, path: path, status: tc.status, response: `{"code":"` + tc.code + `","message":"refused","source":"DAYTONA_API","trace_id":"capacity-trace"}`, check: func(t *testing.T, r *http.Request, b []byte) {
					if verb == "create" && tc.noWait {
						assert.JSONEq(t, `{}`, string(b))
					}
				}})
				// When
				stdout, _, err := runCLI(t, args, requests)
				// Then: final error metadata and the established exit mapping survive.
				require.Equal(t, tc.exit, cerr.ExitCode(err))
				require.Equal(t, tc.code, cerr.DetailsOf(err).Code)
				require.Equal(t, "capacity-trace", cerr.DetailsOf(err).TraceID)
				require.Empty(t, stdout)
			})
		}
	}
}

func TestSandboxCapacity_preservesLatePOSTResult_whenAttemptOutlastsBudget(t *testing.T) {
	for _, verb := range []string{"create", "start", "resume"} {
		for _, accepted := range []bool{false, true} {
			t.Run(verb+"/"+map[bool]string{false: "uncertain", true: "accepted"}[accepted], func(t *testing.T) {
				// Given: a retry is admitted, then answers only after the retry budget.
				path := "/sandboxes"
				args := []string{"sandbox", verb, "--timeout", "500ms"}
				body := `{}`
				var requests []expectedRequest
				if verb != "create" {
					args = append(args, ga2SandboxID)
					path += "/" + ga2SandboxID + "/" + verb
					body = ""
					requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + ga2SandboxID, status: 200, response: sandboxDetailFixture(ga2SandboxID, "linux", "paused")})
				}
				status, response := 500, `{"code":"INTERNAL_ERROR","source":"DAYTONA_API","message":"uncertain"}`
				if accepted {
					status, response = 202, ga2CreateAck
					if verb != "create" {
						response = wakeAck(ga2SandboxID)
					}
				}
				requests = append(requests,
					expectedRequest{method: http.MethodPost, path: path, bodyJSON: body, status: 503, response: `{"code":"OVERLOADED","source":"DAYTONA_API","retryAfterMs":1}`},
					expectedRequest{method: http.MethodPost, path: path, bodyJSON: body, status: status, response: response, check: func(_ *testing.T, _ *http.Request, _ []byte) {
						timer := time.NewTimer(time.Second)
						defer timer.Stop()
						<-timer.C
					}},
				)
				if accepted {
					if verb == "create" {
						requests = append(requests, expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()})
					}
					requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + ga2SandboxID, status: 200, response: sandboxDetailFixture(ga2SandboxID, "linux", "running")})
				}
				// When
				stdout, _, err := runCLI(t, args, requests)
				// Then: acceptance retains its readiness budget, never a stale refusal;
				// an uncertain POST retains its actual error and create retry key.
				if accepted {
					require.NoError(t, err)
					require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
				} else {
					require.Empty(t, stdout)
					require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
					require.Equal(t, "INTERNAL_ERROR", cerr.DetailsOf(err).Code)
					if verb == "create" {
						require.Contains(t, cerr.DetailsOf(err).Hint, "--idempotency-key")
					}
				}
			})
		}
	}
}

type capacityCancelWriter struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *capacityCancelWriter) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if strings.Contains(string(p), "capacity refused; retrying") {
		w.cancel()
	}
	return n, err
}

func TestSandboxCapacity_interruptsCommand_whenRetryPauseIsCancelled(t *testing.T) {
	// Given: --debug exposes the retry decision, so cancellation targets its pause.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(503)
		_, _ = io.WriteString(w, `{"source":"DAYTONA_API","code":"OVERLOADED"}`)
	}))
	defer server.Close()
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
	for _, key := range []string{"DAYTONA_PROFILE", "DAYTONA_ORG", "DAYTONA_PROJECT", "DAYTONA_V2_API_URL"} {
		t.Setenv(key, "")
	}
	var stdout bytes.Buffer
	stderr := &capacityCancelWriter{cancel: cancel}
	root := NewRoot(&stdout, stderr)
	root.SetArgs([]string{"--api-url", server.URL, "--api-key", "k", "-o", "json", "--debug", "sandbox", "create"})
	// When
	err := root.ExecuteContext(ctx)
	// Then
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, cerr.ExitInterrupted, cerr.ExitCode(err))
	require.EqualValues(t, 1, calls.Load())
	require.Empty(t, stdout.String())
	require.Equal(t, 1, strings.Count(stderr.String(), "capacity refused; retrying"))
}
