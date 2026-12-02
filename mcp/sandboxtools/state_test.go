// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type infoDaemon struct {
	read  func(context.Context, DoOptions) (*http.Response, error)
	quiet bool
}

func (d infoDaemon) QuietReads() bool { return d.quiet }
func (d infoDaemon) Do(ctx context.Context, _ *http.Request, _ int64, opts DoOptions) (*http.Response, error) {
	return d.read(ctx, opts)
}

func infoResponse(text string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(text))}
}

func TestInputsFor_whenQuietReadsUnavailable(t *testing.T) {
	// Given
	daemon := infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
		t.Fatal("instructions must not cause a non-quiet read")
		return nil, context.Canceled
	}}
	// When
	inputs := InputsFor(t.Context(), NewState(StateConfig{}), Env{Daemon: daemon, Hold: HoldOn})
	// Then
	require.False(t, inputs.Workdir)
	require.Equal(t, ActivityCalls, inputs.Activity)
}

func TestInfo_whenConcurrentRequestsShareOneRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		var reads atomic.Int32
		daemon := infoDaemon{quiet: true, read: func(ctx context.Context, opts DoOptions) (*http.Response, error) {
			reads.Add(1)
			require.True(t, opts.Quiet)
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		st := NewState(StateConfig{})
		env := Env{SandboxID: "sandbox", Daemon: daemon, OS: OSLinux, Hold: HoldOn}
		var wg sync.WaitGroup
		results := make(chan InstructionInputs, 10)
		// When
		for range 10 {
			wg.Go(func() { results <- InputsFor(t.Context(), st, env) })
		}
		wg.Wait()
		// Then
		require.EqualValues(t, 1, reads.Load())
		for range 10 {
			result := <-results
			require.False(t, result.Workdir)
			require.Equal(t, ActivityCalls, result.Activity)
		}
	})
}

func TestInfo_whenFailureCachingDependsOnDelivery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		quiet bool
		err   error
		reads int32
	}{
		{"quiet timeout", true, context.DeadlineExceeded, 1},
		{"ordinary timeout", false, context.DeadlineExceeded, 2},
		{"route outcome", true, &OutcomeError{Code: "SANDBOX_WAKING"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			var reads atomic.Int32
			daemon := infoDaemon{quiet: tc.quiet, read: func(context.Context, DoOptions) (*http.Response, error) {
				reads.Add(1)
				return nil, tc.err
			}}
			st := NewState(StateConfig{})
			env := Env{SandboxID: "sandbox", Daemon: daemon}
			st.sandboxInfo(t.Context(), env)
			// When
			st.sandboxInfo(t.Context(), env)
			// Then
			require.Equal(t, tc.reads, reads.Load())
		})
	}
}

func TestInfo_whenSuccessfulCacheExpires(t *testing.T) {
	// Given
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var reads atomic.Int32
	st := NewState(StateConfig{Now: func() time.Time { return now }})
	daemon := infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
		reads.Add(1)
		return infoResponse(`{"workDir":"/app","buildTime":"2026-11-01T00:00:00Z"}`), nil
	}}
	env := Env{SandboxID: "sandbox", Daemon: daemon, Hold: HoldOn}
	InputsFor(t.Context(), st, env)
	now = now.Add(10 * time.Minute)
	// When
	inputs := InputsFor(t.Context(), st, env)
	// Then
	require.EqualValues(t, 2, reads.Load())
	require.True(t, inputs.Workdir)
	require.Equal(t, ActivityProcess, inputs.Activity)
}

func TestSandboxInfo_whenSharedReadWasCancelledStartsAFreshRead(t *testing.T) {
	// Given: the only caller of a read left, cancelling it, and the read has
	// not finished yet.
	gate, firstDone := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	var reads atomic.Int32
	daemon := infoDaemon{quiet: true, read: func(ctx context.Context, _ DoOptions) (*http.Response, error) {
		if reads.Add(1) == 1 {
			defer close(firstDone)
			<-ctx.Done()
			<-gate
			return nil, ctx.Err()
		}
		return infoResponse(`{"workDir":"/app"}`), nil
	}}
	state := NewState(StateConfig{})
	defer state.Close()
	env := Env{SandboxID: "sandbox", OS: OSLinux, Daemon: daemon}
	first, cancel := context.WithCancel(t.Context())
	left := make(chan struct{})
	go func() {
		defer close(left)
		state.sandboxInfo(first, env)
	}()
	require.Eventually(t, func() bool { return reads.Load() > 0 }, 10*time.Second, time.Millisecond)
	cancel()
	<-left
	timer := time.AfterFunc(time.Second, release)
	defer func() {
		timer.Stop()
		release()
		<-firstDone
	}()
	// When: another caller asks.
	info := state.sandboxInfo(t.Context(), env)
	// Then: it gets an answer of its own, not the cancelled read's.
	require.Equal(t, "/app", info.directory)
	require.Equal(t, int32(2), reads.Load())
}
