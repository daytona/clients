// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/require"
)

func TestImageSlotStaysHeldUntilResponseWriteFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: all eight image slots belong to responses not yet written.
		state := sandboxtools.NewState(sandboxtools.StateConfig{})
		defer state.Close()
		releases := &ResultReleases{}
		defer releases.Close()
		env := sandboxtools.Env{SandboxID: "s1", OS: sandboxtools.OSLinux,
			Grant: sandboxtools.Grant{FS: true}, Daemon: imageFixture{}}
		args := json.RawMessage(`{"path":"/image.png"}`)
		for i := range 8 {
			result := sandboxtools.Run(t.Context(), state, env, "sandbox_read_file", args, nil)
			require.False(t, result.Tool.IsError)
			id, err := jsonrpc.MakeID(float64(i + 1))
			require.NoError(t, err)
			releases.Hold(id, result.Release)
		}
		wire := newBlockedConnection()
		writer := &resultWriter{WriteCloser: wire, results: releases, calls: newOpenCalls()}
		done := make(chan error, 1)
		go func() { _, err := writer.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`)); done <- err }()
		<-wire.entered
		limited, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		ninth := sandboxtools.Run(limited, state, env, "sandbox_read_file", args, nil)
		defer ninth.Release()
		require.Equal(t, "SERVICE_UNAVAILABLE", ninth.Code)

		// When: the response completes its actual write.
		wire.unblock()
		require.NoError(t, <-done)

		// Then: one image slot is available again.
		next := sandboxtools.Run(t.Context(), state, env, "sandbox_read_file", args, nil)
		defer next.Release()
		require.False(t, next.Tool.IsError)
	})
}

func TestResultReleaseWhenResponseWriteFails(t *testing.T) {
	// Given.
	releases := &ResultReleases{}
	var released atomic.Int64
	id, err := jsonrpc.MakeID("request")
	require.NoError(t, err)
	releases.Hold(id, func() { released.Add(1) })
	wire := newBlockedConnection()
	wire.err = io.ErrClosedPipe
	wire.unblock()
	writer := &resultWriter{WriteCloser: wire, results: releases, calls: newOpenCalls()}

	// When.
	_, err = writer.Write([]byte(`{"jsonrpc":"2.0","id":"request","result":{}}`))

	// Then.
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.EqualValues(t, 1, released.Load())
}

func TestAbandonedResponseDoesNotReleaseReusedRequestID(t *testing.T) {
	// Given: an old cancellation callback can run after an ID was reused.
	releases := &ResultReleases{}
	id, err := jsonrpc.MakeID("cancelled")
	require.NoError(t, err)
	var old, fresh atomic.Int64
	abandon := releases.Hold(id, func() { old.Add(1) })
	releases.take(id).release()
	releases.Hold(id, func() { fresh.Add(1) })
	defer releases.Close()

	// When.
	abandon()

	// Then.
	require.EqualValues(t, 1, old.Load())
	require.Zero(t, fresh.Load())
}

func TestAbandonReleasesOnlyItsResultWhenRequestIDIsPendingTwice(t *testing.T) {
	for _, lateFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh_result_first", true: "late_result_first"}[lateFirst], func(t *testing.T) {
			// Given: a cancelled handler and a fresh handler finish with the same ID.
			releases := &ResultReleases{}
			defer releases.Close()
			id, err := jsonrpc.MakeID("reused")
			require.NoError(t, err)
			var late, fresh atomic.Int64
			var abandon func()
			if lateFirst {
				abandon = releases.Hold(id, func() { late.Add(1) })
				releases.Hold(id, func() { fresh.Add(1) })
			} else {
				releases.Hold(id, func() { fresh.Add(1) })
				abandon = releases.Hold(id, func() { late.Add(1) })
			}

			// When: the cancelled handler discards only its own result.
			abandon()

			// Then: the fresh result remains held until its response finishes.
			require.EqualValues(t, 1, late.Load())
			require.Zero(t, fresh.Load())
			pending := releases.take(id)
			require.NotNil(t, pending)
			pending.release()
			require.EqualValues(t, 1, fresh.Load())
			require.EqualValues(t, 1, late.Load())
		})
	}
}

func TestHTTPReturnReleasesLateResults(t *testing.T) {
	// Given: HTTP returned before a cancelled tool handler finished.
	releases := &ResultReleases{}
	releases.Close()
	id, err := jsonrpc.MakeID("late")
	require.NoError(t, err)
	var released atomic.Int64

	// When.
	releases.Hold(id, func() { released.Add(1) })
	releases.Close()

	// Then.
	require.EqualValues(t, 1, released.Load())
}

func TestConnectionCloseReleasesOutstandingResults(t *testing.T) {
	// Given.
	releases := &ResultReleases{}
	id, err := jsonrpc.MakeID("abandoned")
	require.NoError(t, err)
	var released atomic.Int64
	releases.Hold(id, func() { released.Add(1) })
	writer := &resultWriter{WriteCloser: newBlockedConnection(), results: releases, calls: newOpenCalls()}

	// When.
	require.NoError(t, writer.Close())
	require.NoError(t, writer.Close())

	// Then.
	require.EqualValues(t, 1, released.Load())
}

// This narrow wire fake serves only the absolute-path image read. Keeping it
// in-process lets synctest prove semaphore timing without wall-clock sleeps.
type imageFixture struct{}

func (imageFixture) QuietReads() bool { return false }
func (imageFixture) Do(ctx context.Context, req *http.Request, limit int64, _ sandboxtools.DoOptions) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.Method != http.MethodGet || req.URL.Path != "/files/download" {
		return nil, errors.New("unexpected image fixture request")
	}
	data := "\x89PNG\r\n\x1a\n"
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
		ContentLength: int64(len(data)), Body: sandboxtools.LimitBody(io.NopCloser(strings.NewReader(data)), limit)}, nil
}

type blockedConnection struct {
	entered chan struct{}
	proceed chan struct{}
	once    sync.Once
	err     error
}

func newBlockedConnection() *blockedConnection {
	return &blockedConnection{entered: make(chan struct{}), proceed: make(chan struct{})}
}
func (c *blockedConnection) unblock()     { c.once.Do(func() { close(c.proceed) }) }
func (c *blockedConnection) Close() error { c.unblock(); return nil }
func (c *blockedConnection) Write(data []byte) (int, error) {
	close(c.entered)
	<-c.proceed
	if c.err != nil {
		return 0, c.err
	}
	return len(data), nil
}

func TestReusedRequestIDReleasesOneResultPerWrittenResponse(t *testing.T) {
	// Given: a client reused one ID for two concurrent requests, and both
	// results hold a slot.
	releases := &ResultReleases{}
	defer releases.Close()
	id, err := jsonrpc.MakeID("reused")
	require.NoError(t, err)
	var released atomic.Int64
	releases.Hold(id, func() { released.Add(1) })
	releases.Hold(id, func() { released.Add(1) })

	// When: the first response with that ID is written.
	releases.take(id).release()

	// Then: only one slot is free until the second response is written.
	require.EqualValues(t, 1, released.Load())
	releases.take(id).release()
	require.EqualValues(t, 2, released.Load())
	require.Nil(t, releases.take(id))
}
