// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func capacityRefusal(t *testing.T, w http.ResponseWriter, status int, code string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	writeJSON(t, w, map[string]string{
		"code": code, "source": SourceAPI, "message": "capacity refusal",
		"trace_id": "capacity-trace", "requestId": "capacity-request",
	})
}

func TestCapacity_whenStatusOrCodeVaries(t *testing.T) {
	for _, call := range capacityCalls() {
		for _, tc := range []struct {
			status int
			code   string
			retry  bool
		}{
			{503, CodeServiceUnavailable, true},
			{503, CodeLimitExceeded, true},
			{503, "FUTURE_CODE", true},
			{503, "", true},
			{429, CodeRateLimited, true},
			{429, "", true},
			{429, "FUTURE_CODE", true},
			{429, CodeLimitExceeded, false},
			{400, CodeBadRequest, false},
			{401, CodeUnauthorized, false},
			{402, CodeOrgSuspended, false},
			{403, CodeForbidden, false},
			{404, CodeNotFound, false},
			{408, CodeRequestTimeout, false},
			{409, CodeSandboxTransitionInProgress, false},
			{500, CodeInternalServerError, false},
			{501, CodeNotImplemented, false},
			{502, "BAD_GATEWAY", false},
			{504, "GATEWAY_TIMEOUT", false},
		} {
			t.Run(call.name+"/"+strconv.Itoa(tc.status)+"/"+tc.code, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given one refusal, then an accepted submission.
					posts := 0
					sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
						if capacityBuildResponse(t, w, r) {
							return
						}
						if r.Method == http.MethodGet {
							writeJSON(t, w, sandboxFixture("sbx"))
							return
						}
						posts++
						if posts == 1 {
							capacityRefusal(t, w, tc.status, tc.code)
							return
						}
						writeJSON(t, w, map[string]string{"id": "sbx", "status": "running"})
					})
					// When a waiting operation is submitted.
					err := call.call(t.Context(), sandbox, 10*time.Second)
					// Then only the safe refusal statuses retry.
					if tc.retry {
						require.NoError(t, err)
						require.Equal(t, 2, posts)
						return
					}
					var failure *Error
					require.ErrorAs(t, err, &failure)
					require.Equal(t, tc.status, failure.StatusCode)
					require.Equal(t, tc.code, failure.Code)
					require.Equal(t, SourceAPI, failure.Source)
					require.Equal(t, "capacity-trace", failure.TraceID)
					require.Equal(t, "capacity-request", failure.RequestID)
					require.Equal(t, 1, posts)
				})
			})
		}
	}
}

func TestCapacity_whenNoWaitIsSelected(t *testing.T) {
	for _, call := range capacityCalls() {
		t.Run(call.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a capacity refusal and an explicitly skipped wait.
				posts := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if capacityBuildResponse(t, w, r) {
						return
					}
					posts++
					w.Header().Set("Retry-After", "0")
					capacityRefusal(t, w, 503, CodeServiceUnavailable)
				})
				started := time.Now()
				// When submitting without a wait.
				err := call.call(t.Context(), sandbox, NoWait)
				// Then the refusal returns immediately with no retry.
				require.ErrorIs(t, err, ErrServiceUnavailable)
				require.Equal(t, 1, posts)
				require.Zero(t, time.Since(started))
			})
		})
	}
}

func TestCapacity_whenRetryHintVaries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string
		body   map[string]any
		want   time.Duration
	}{
		{"seconds", "", map[string]any{"retry_after_seconds": 3}, 3 * time.Second},
		{"milliseconds", "", map[string]any{"retryAfterMs": 250}, 250 * time.Millisecond},
		{"header", "2", nil, 2 * time.Second},
		{"http date", "Tue, 15 Dec 2026 00:00:04 GMT", nil, 4 * time.Second},
		{"large", "12", nil, 12 * time.Second},
		{"invalid", "bogus", map[string]any{"retry_after_seconds": "bad"}, time.Second},
		{"zero milliseconds", "3", map[string]any{"retryAfterMs": 0}, 0},
		{"zero seconds", "3", map[string]any{"retry_after_seconds": 0}, 0},
		{"zero header", "0", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a single refusal with a retry hint.
				posts := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					posts++
					if posts == 1 {
						header := tc.header
						if tc.name == "http date" {
							header = time.Now().Add(tc.want).UTC().Format(http.TimeFormat)
						}
						w.Header().Set("Retry-After", header)
						body := map[string]any{"code": CodeServiceUnavailable}
						for key, value := range tc.body {
							body[key] = value
						}
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(503)
						writeJSON(t, w, body)
						return
					}
					writeJSON(t, w, map[string]string{"id": "sbx", "status": "running"})
				})
				started := time.Now()
				// When creating with enough budget for the whole hint.
				_, err := sandbox.client.Create(t.Context(), "", nil)
				// Then body and header hints determine the pause, uncapped.
				require.NoError(t, err)
				require.Equal(t, tc.want, time.Since(started))
				require.Equal(t, 2, posts)
			})
		})
	}
}
