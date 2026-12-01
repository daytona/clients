// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// This transport keeps waits inside the synctest bubble; real socket I/O does
// not durably block its virtual clock. HTTP-backed fixtures cover the wire.
type execTimeDaemon struct {
	startDelay time.Duration
	readDelay  time.Duration
	wait       time.Duration
	created    bool
	requests   []string
}

func (*execTimeDaemon) QuietReads() bool { return false }

func (d *execTimeDaemon) Do(
	ctx context.Context, req *http.Request, limit int64, _ DoOptions,
) (*http.Response, error) {
	d.requests = append(d.requests, req.Method+" "+req.URL.Path)
	body := `{"id":"process-1","kind":"exec","state":"running","createdAt":"2026-01-01T00:00:00Z","truncatedHead":false}`
	switch req.URL.Path {
	case "/info":
		body = `{"workDir":"/workspace","buildTime":"2026-10-10T00:00:00Z"}`
	case "/processes":
		if req.Method == http.MethodGet {
			body = `{"items":[]}`
			break
		}
		d.created = true
		ms, err := strconv.ParseInt(req.URL.Query().Get("waitMs"), 10, 64)
		if err != nil {
			return nil, err
		}
		d.wait = time.Duration(ms) * time.Millisecond
		delay := d.startDelay + d.wait
		if ms == 0 {
			<-ctx.Done() // Zero really is an unbounded wait, not a successful fixture.
			return nil, ctx.Err()
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
		body = strings.TrimSuffix(body, "}") + `,"logs":{"frames":[],"nextCursor":"","eof":false,"truncatedHead":false}}`
	case "/processes/process-1":
		timer := time.NewTimer(d.readDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: LimitBody(io.NopCloser(strings.NewReader(body)), limit),
	}, nil
}

func TestExecDeadline_whenStartupAlreadySpentBudgetPreservesReserve(t *testing.T) {
	for _, tc := range []struct {
		name       string
		elapsed    time.Duration
		startDelay time.Duration
		args       string
		wantWait   time.Duration
	}{
		{"28 seconds", 28 * time.Second, 0, `{"command":"run","wait_seconds":40}`, 12 * time.Second},
		{"39 seconds plus create", 39 * time.Second, 3 * time.Second, `{"command":"run","wait_seconds":40}`, time.Second},
		{"reserve spent", 41 * time.Second, 0, `{"command":"run","wait_seconds":40}`, time.Millisecond},
		{"zero", 0, 0, `{"command":"run","wait_seconds":0}`, time.Millisecond},
		{"background", 0, 0, `{"command":"run","wait_seconds":600,"background":true}`, 2 * time.Second},
		{"default", 0, 0, `{"command":"run"}`, 30 * time.Second},
		{"long without token", 0, 0, `{"command":"run","wait_seconds":600}`, 40 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given
				state := NewState(StateConfig{})
				defer state.Close()
				daemon := &execTimeDaemon{startDelay: tc.startDelay}
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				start := time.Now()
				timer := time.NewTimer(tc.elapsed)
				<-timer.C
				// When
				result := Run(ctx, state, Env{
					SandboxID: "sandbox", Daemon: daemon, OS: OSLinux, Grant: Grant{Exec: true},
				}, "sandbox_exec", json.RawMessage(tc.args), nil)
				// Then
				require.False(t, result.Tool.IsError)
				require.Equal(t, tc.wantWait, daemon.wait)
				require.Less(t, time.Since(start), 45*time.Second)
				text, ok := result.Tool.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				require.Contains(t, text.Text, "process_id: process-1")
				require.Contains(t, text.Text, "waited_seconds: "+strconv.FormatFloat((tc.wantWait+tc.startDelay).Seconds(), 'f', 3, 64))
			})
		})
	}
}

func TestExecDeadline_whenClientCancelsLeavesCreatedProcessRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		state := NewState(StateConfig{})
		defer state.Close()
		daemon := &execTimeDaemon{}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
		defer cancel()
		go func() {
			timer := time.NewTimer(12 * time.Second)
			<-timer.C
			cancel()
		}()
		// When
		result := Run(ctx, state, Env{
			SandboxID: "sandbox", Daemon: daemon, Grant: Grant{Exec: true},
		}, "sandbox_exec", json.RawMessage(`{"command":"run","wait_seconds":90}`), nil)
		// Then
		require.Equal(t, "REQUEST_CANCELLED", result.Code)
		require.True(t, result.Delivered)
		require.True(t, daemon.created)
		require.Equal(t, []string{"GET /info", "POST /processes"}, daemon.requests)
	})
}

func TestExecDeadline_whenProgressWaitEndsStopsBeforeReadingOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		state := NewState(StateConfig{})
		defer state.Close()
		daemon := &execTimeDaemon{readDelay: 21 * time.Second}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
		defer cancel()
		events := make(chan float64, 10)
		progress := func(_ context.Context, value float64, _ string) { events <- value }
		// When
		result := Run(ctx, state, Env{
			SandboxID: "sandbox", Daemon: daemon, Grant: Grant{Exec: true},
		}, "sandbox_exec", json.RawMessage(`{"command":"run","wait_seconds":31}`), progress)
		// Then
		require.False(t, result.Tool.IsError)
		require.Equal(t, 31*time.Second, daemon.wait)
		require.Len(t, events, 3)
		for _, expected := range []float64{10, 20, 30} {
			require.InDelta(t, expected, <-events, 0)
		}
		text, ok := result.Tool.Content[0].(*mcp.TextContent)
		require.True(t, ok)
		require.Contains(t, text.Text, "waited_seconds: 31.000")
	})
}
