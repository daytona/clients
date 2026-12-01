// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

var errWaitClose = errors.New("wait body close failed")

type waitCloseFailure struct{ sandboxtools.Daemon }

// The four parameters implement the daemon interface while only replacing Close.
func (d waitCloseFailure) Do(
	ctx context.Context, req *http.Request, limit int64, opts sandboxtools.DoOptions,
) (*http.Response, error) {
	resp, err := d.Daemon.Do(ctx, req, limit, opts)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(req.URL.Path, "/wait") {
		resp.Body = waitCloseBody{resp.Body}
	}
	return resp, nil
}

type waitCloseBody struct{ io.ReadCloser }

func (body waitCloseBody) Close() error {
	return errors.Join(body.ReadCloser.Close(), errWaitClose)
}

func TestProcessWait_whenResponseCloseFailsReportsError(t *testing.T) {
	// Given
	h := newKillTest(t)
	h.transport = waitCloseFailure{h.daemon}
	id := h.daemon.PutProcess(sandboxtest.Process{})
	// When
	result := h.run(t.Context(), killTestInput{ProcessID: id})
	// Then
	require.True(t, result.Tool.IsError)
	require.Equal(t, "INVALID_RESPONSE", result.Code)
	require.True(t, result.Delivered)
}

func TestProcessWait_whenResponseIsInvalidReturnsBoundedToolError(t *testing.T) {
	for _, body := range []string{
		`{"reason":3}`,
		`{"reason":"exited","exitCode":2147483648}`,
		`{"reason":"exited","exitCode":-2147483649}`,
		`{"reason":"exited"}{}`,
		`null`,
		`{"reason":"` + strings.Repeat("x", 1<<20) + `"}`,
	} {
		t.Run(body[:min(20, len(body))], func(t *testing.T) {
			// Given
			h := newKillTest(t)
			id := h.daemon.PutProcess(sandboxtest.Process{})
			h.daemon.Handle("GET /processes/{id}/wait", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if _, err := w.Write([]byte(body)); err != nil {
					return // The bounded reader may close before consuming the body.
				}
			})
			// When
			result := h.run(t.Context(), killTestInput{ProcessID: id})
			// Then
			require.True(t, result.Tool.IsError)
			require.Contains(t, []string{"INVALID_RESPONSE", "PAYLOAD_TOO_LARGE"}, result.Code)
			require.True(t, result.Delivered)
		})
	}
}

func TestProcessWait_whenLongHoldSendsProgressAndStopsBeforeReturn(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.Handle("POST /processes/{id}/signals", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	synctest.Test(t, func(t *testing.T) {
		id := daemon.PutProcess(sandboxtest.Process{Kind: "code", SessionID: "kernel-1"})
		state := sandboxtools.NewState(sandboxtools.StateConfig{})
		defer state.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		var ticks []float64
		raw, err := json.Marshal(killTestInput{ProcessID: id})
		require.NoError(t, err)
		started := time.Now()
		// When
		result := sandboxtools.Run(ctx, state, sandboxtools.Env{
			SandboxID: "sandbox", Daemon: daemon.InProcess(), OS: sandboxtools.OSLinux,
			Grant: sandboxtools.Grant{Exec: true},
		}, "sandbox_process_kill", raw, func(_ context.Context, elapsed float64, _ string) {
			ticks = append(ticks, elapsed)
		})
		// Then
		require.False(t, result.Tool.IsError)
		require.Equal(t, 30*time.Second, time.Since(started))
		require.GreaterOrEqual(t, len(ticks), 2)
		require.Equal(t, []float64{10, 20}, ticks[:2])
		count := len(ticks)
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		<-timer.C
		synctest.Wait()
		require.Len(t, ticks, count)
		result.Release()
	})
}
