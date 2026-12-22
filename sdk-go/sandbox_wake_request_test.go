// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWake_sendsQueueTimeoutOnlyWhenSet(t *testing.T) {
	seconds := func(d time.Duration) *time.Duration { return &d }
	for name, test := range map[string]struct {
		timeout *time.Duration
		body    string
	}{
		"unset":   {nil, ""},
		"seconds": {seconds(30 * time.Second), `{"queue_timeout_seconds":30}`},
		"zero":    {seconds(0), `{"queue_timeout_seconds":0}`},
		"forever": {seconds(WaitForever), `{"queue_timeout_seconds":-1}`},
	} {
		for _, wake := range wakeActions() {
			t.Run(name+"/"+wake.action, func(t *testing.T) {
				// Given
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"POST /sandboxes/sbx/" + wake.action: jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
				})
				sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
				require.NoError(t, err)
				// When
				err = wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: NoWait, QueueTimeout: test.timeout})
				// Then
				require.NoError(t, err)
				requests := fake.requests()
				require.Len(t, requests, 1)
				if test.body == "" {
					require.Empty(t, requests[0].Body)
				} else {
					require.JSONEq(t, test.body, string(requests[0].Body))
				}
			})
		}
	}
}

func TestWake_whenQueueTimeoutIsInvalidOrMisplaced_refusesWithoutARequest(t *testing.T) {
	fraction, whole := 1500*time.Millisecond, 30*time.Second
	calls := map[string]func(*Sandbox, *LifecycleWaitOptions) error{
		"start fraction": func(s *Sandbox, _ *LifecycleWaitOptions) error {
			return s.Start(t.Context(), &LifecycleWaitOptions{QueueTimeout: &fraction})
		},
		"resume negative": func(s *Sandbox, _ *LifecycleWaitOptions) error {
			negative := -2 * time.Second
			return s.Resume(t.Context(), &LifecycleWaitOptions{QueueTimeout: &negative})
		},
		"stop":   func(s *Sandbox, opts *LifecycleWaitOptions) error { return s.Stop(t.Context(), opts) },
		"pause":  func(s *Sandbox, opts *LifecycleWaitOptions) error { return s.Pause(t.Context(), opts) },
		"delete": func(s *Sandbox, opts *LifecycleWaitOptions) error { return s.Delete(t.Context(), opts) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			// When
			err = call(sandbox, &LifecycleWaitOptions{QueueTimeout: &whole})
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.Empty(t, fake.requests())
		})
	}
}

func TestWake_whenRefusedForCapacity_returnsTheRefusalWithItsRetryHint(t *testing.T) {
	for _, wake := range wakeActions()[:2] {
		t.Run(wake.action, func(t *testing.T) {
			// Given a 503 with a retry hint.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/" + wake.action: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Retry-After", "7")
					capacityRefusal(t, w, http.StatusServiceUnavailable, CodeServiceUnavailable)
				},
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			// When
			err = wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then it is not retried and keeps the hint.
			require.ErrorIs(t, err, ErrServiceUnavailable)
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, 7*time.Second, detail.RetryAfter)
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestParseWakeAccepted(t *testing.T) {
	deadline, err := time.Parse(time.RFC3339, wakeDeadline)
	require.NoError(t, err)
	pending := true
	for name, test := range map[string]struct {
		body string
		want wakeAccepted
	}{
		"empty":         {``, wakeAccepted{}},
		"not json":      {`nope`, wakeAccepted{}},
		"older server":  {`{"id":"sbx","status":"stopped"}`, wakeAccepted{status: "stopped"}},
		"null version":  {`{"version":null}`, wakeAccepted{}},
		"fraction":      {`{"version":1.5}`, wakeAccepted{}},
		"negative":      {`{"version":-1}`, wakeAccepted{}},
		"too large":     {`{"version":1e300}`, wakeAccepted{}},
		"string fields": {`{"version":"5","start_pending":"yes","start_timeout_at":"soon"}`, wakeAccepted{}},
		"complete": {
			`{"status":"stopped","version":5,"start_pending":true,"start_timeout_at":"` + wakeDeadline + `"}`,
			wakeAccepted{
				status: "stopped", fence: wakeFence{version: 5, timeoutAt: deadline}, hasFence: true,
				startPending: &pending,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, test.want, parseWakeAccepted([]byte(test.body)))
		})
	}
}
