// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestProcessKill_whenPIDAppearsPollsThenSignals(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		t.Run(map[bool]string{false: "pid", true: "terminal"}[terminal], func(t *testing.T) {
			// Given
			h := newKillTest(t)
			h.transport = h.daemon.InProcess()
			synctest.Test(t, func(t *testing.T) {
				// Release results and join cleanup before leaving the clock bubble.
				defer h.state.Close()
				id := h.daemon.PutProcess(sandboxtest.Process{State: "starting"})
				started := time.Now()
				var reads []time.Duration
				h.daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
					if req.URL.Path == "/processes/"+id {
						reads = append(reads, time.Since(started))
					}
					return nil
				})
				go func() {
					timer := time.NewTimer(450 * time.Millisecond)
					defer timer.Stop()
					<-timer.C
					if terminal {
						h.daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "failed"})
					} else {
						h.daemon.PutProcess(sandboxtest.Process{ID: id, State: "running"})
					}
				}()
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				// When
				result := h.run(ctx, killTestInput{ProcessID: id})
				defer result.Release()
				// Then
				wantStatus := "signaled"
				if terminal {
					wantStatus = "failed"
				}
				require.Equal(t, wantStatus, h.output(result).Status)
				require.Equal(t, 600*time.Millisecond, time.Since(started))
				require.Equal(t, []time.Duration{0, 0, 200 * time.Millisecond, 400 * time.Millisecond, 600 * time.Millisecond}, reads[:5])
				signals := 0
				for _, request := range h.daemon.Requests() {
					if request.Method == http.MethodPost {
						signals++
					}
				}
				require.Equal(t, map[bool]int{false: 2, true: 1}[terminal], signals)
			})
		})
	}
}

func TestProcessKill_whenPIDNeverAppearsHonorsDeadlineReserve(t *testing.T) {
	// Given
	h := newKillTest(t)
	h.transport = h.daemon.InProcess()
	synctest.Test(t, func(t *testing.T) {
		defer h.state.Close()
		id := h.daemon.PutProcess(sandboxtest.Process{State: "starting"})
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		started := time.Now()
		// When
		result := h.run(ctx, killTestInput{ProcessID: id})
		defer result.Release()
		// Then
		require.True(t, result.Tool.IsError)
		require.Equal(t, "REQUEST_TIMEOUT", result.Code)
		require.Equal(t, time.Second, time.Since(started))
		record, ok := h.daemon.Process(id)
		require.True(t, ok)
		require.Equal(t, "starting", record.State)
	})
}

func TestProcessKill_whenPIDPollIsCancelledStopsRequests(t *testing.T) {
	// Given
	h := newKillTest(t)
	h.transport = h.daemon.InProcess()
	synctest.Test(t, func(t *testing.T) {
		defer h.state.Close()
		id := h.daemon.PutProcess(sandboxtest.Process{State: "starting"})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			timer := time.NewTimer(450 * time.Millisecond)
			defer timer.Stop()
			<-timer.C
			cancel()
		}()
		started := time.Now()
		// When
		result := h.run(ctx, killTestInput{ProcessID: id})
		defer result.Release()
		// Then
		require.Equal(t, "REQUEST_CANCELLED", result.Code)
		require.Equal(t, 450*time.Millisecond, time.Since(started))
		require.Len(t, h.daemon.Requests(), 5)
	})
}

func TestProcessKill_whenCodeIgnoresInterruptReportsRunningAfterWait(t *testing.T) {
	// Given
	h := newKillTest(t)
	h.transport = h.daemon.InProcess()
	h.daemon.Handle("POST /processes/{id}/signals", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	synctest.Test(t, func(t *testing.T) {
		defer h.state.Close()
		id := h.daemon.PutProcess(sandboxtest.Process{Kind: "code", SessionID: "kernel-1"})
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		started := time.Now()
		// When
		result := h.run(ctx, killTestInput{ProcessID: id})
		defer result.Release()
		// Then
		output := h.output(result)
		require.Equal(t, "running", output.Status)
		require.Nil(t, output.ExitCode)
		require.Equal(t, "kernel-1", output.SessionID)
		require.NotEmpty(t, output.Note)
		require.Equal(t, 7*time.Second, time.Since(started))
		require.Equal(t, "7000", h.daemon.Requests()[2].Query.Get("timeoutMs"))
	})
}

func TestProcessKill_whenWaitHoldExpiresStillReadsTerminalRecord(t *testing.T) {
	// Given
	h := newKillTest(t)
	h.transport = h.daemon.InProcess()
	h.daemon.Handle("POST /processes/{id}/signals", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h.daemon.Handle("GET /processes/{id}/wait", func(w http.ResponseWriter, r *http.Request) {
		h.daemon.FinishProcess(r.PathValue("id"), sandboxtest.ExitResult{Reason: "exited"})
		w.Header().Set("Content-Type", "application/json")
		_, err := w.Write([]byte(`{"reason":"timed_out"}`))
		assert.NoError(t, err)
	})
	id := h.daemon.PutProcess(sandboxtest.Process{})
	// When
	result := h.run(t.Context(), killTestInput{ProcessID: id})
	// Then
	require.Equal(t, "exited", h.output(result).Status)
}
