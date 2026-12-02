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

// routeWaitDaemon is a proxy's view of a sandbox whose route arrives at ready:
// it answers quiet reads at once that the sandbox is not running, and holds
// every other request until the route arrives, then sends it with the query
// as of then. execTimeDaemon behind it answers a create when its waitMs ends,
// startDelay later; this answers a wait when its timeoutMs ends.
type routeWaitDaemon struct {
	*execTimeDaemon
	ready time.Time
}

func (*routeWaitDaemon) QuietReads() bool { return true }

func (d *routeWaitDaemon) Do(ctx context.Context, req *http.Request, limit int64, opts DoOptions) (*http.Response, error) {
	if wait := time.Until(d.ready); wait > 0 {
		if opts.Quiet {
			return nil, &OutcomeError{Status: http.StatusConflict, Code: "SANDBOX_NOT_RUNNING", Delivery: NotDelivered}
		}
		if !sleepUntilDone(ctx, wait) {
			return nil, ctx.Err()
		}
	}
	if opts.QueryAtSend != nil {
		req = req.Clone(ctx)
		req.URL.RawQuery = opts.QueryAtSend().Encode()
	}
	body := ""
	switch req.URL.Path {
	case "/processes/process-1/wait":
		ms, err := strconv.ParseInt(req.URL.Query().Get("timeoutMs"), 10, 64)
		if err != nil {
			return nil, err
		}
		d.wait = time.Duration(ms) * time.Millisecond
		if !sleepUntilDone(ctx, d.wait) {
			return nil, ctx.Err()
		}
		body = `{"reason":"timed_out"}`
	case "/processes/process-1/logs":
		body = `{"frames":[],"nextCursor":"","eof":false,"truncatedHead":false}`
	default:
		return d.execTimeDaemon.Do(ctx, req, limit, opts)
	}
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: LimitBody(io.NopCloser(strings.NewReader(body)), limit),
	}, nil
}

// sleepUntilDone waits for d, or until ctx ends; it reports whether d passed.
func sleepUntilDone(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func TestExecDeadline_whenRouteArrivesLateWaitsWhatIsLeft(t *testing.T) {
	for _, tc := range []struct {
		name       string
		ready      time.Duration
		startDelay time.Duration
		tool, args string
		wantWait   time.Duration
	}{
		{
			name: "route at 28 seconds", ready: 28 * time.Second,
			tool: "sandbox_exec", args: `{"command":"run","wait_seconds":40}`, wantWait: 12 * time.Second,
		},
		{
			name: "route at 39 seconds plus create", ready: 39 * time.Second, startDelay: 3 * time.Second,
			tool: "sandbox_exec", args: `{"command":"run","wait_seconds":40}`, wantWait: time.Second,
		},
		{
			name: "route at 20 seconds, default wait", ready: 20 * time.Second,
			tool: "sandbox_exec", args: `{"command":"run"}`, wantWait: 20 * time.Second,
		},
		{
			name: "logs, route at 20 seconds", ready: 20 * time.Second,
			tool: "sandbox_process_logs", args: `{"process_id":"process-1","wait_seconds":30}`, wantWait: 20 * time.Second,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: requests wait for the sandbox's route before they leave.
				state := NewState(StateConfig{})
				defer state.Close()
				start := time.Now()
				daemon := &routeWaitDaemon{execTimeDaemon: &execTimeDaemon{startDelay: tc.startDelay}, ready: start.Add(tc.ready)}
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				// When
				result := Run(ctx, state, Env{
					SandboxID: "sandbox", Daemon: daemon, OS: OSLinux, Grant: Grant{Exec: true},
				}, tc.tool, json.RawMessage(tc.args), nil)
				// Then: the wait was what was left after the route, so the call
				// returned the process in time.
				text, ok := result.Tool.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				require.False(t, result.Tool.IsError, text.Text)
				require.Equal(t, tc.wantWait, daemon.wait)
				require.Less(t, time.Since(start), 45*time.Second)
				require.Contains(t, text.Text, "process_id: process-1")
			})
		})
	}
}
