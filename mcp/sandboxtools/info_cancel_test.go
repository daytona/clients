// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInfo_whenOneWaiterCancelsOtherWaiterContinues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		release := make(chan struct{})
		daemon := infoDaemon{read: func(ctx context.Context, _ DoOptions) (*http.Response, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return infoResponse(`{"workDir":"/app"}`), nil
			}
		}}
		st := NewState(StateConfig{})
		env := Env{SandboxID: "sandbox", Daemon: daemon}
		firstCtx, cancelFirst := context.WithCancel(t.Context())
		defer cancelFirst()
		first, second := make(chan sandboxInfo, 1), make(chan sandboxInfo, 1)
		go func() { first <- st.sandboxInfo(firstCtx, env) }()
		synctest.Wait()
		go func() { second <- st.sandboxInfo(t.Context(), env) }()
		synctest.Wait()
		// When
		cancelFirst()
		synctest.Wait()
		close(release)
		// Then
		require.ErrorIs(t, (<-first).err, context.Canceled)
		require.Equal(t, "/app", (<-second).directory)
	})
}

func TestRun_whenCancelledBeforeEntryMakesNoRequest(t *testing.T) {
	// Given
	var reads atomic.Int32
	daemon := infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
		reads.Add(1)
		return nil, context.Canceled
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// When
	result := Run(ctx, NewState(StateConfig{}), Env{Daemon: daemon, Grant: Grant{FS: true}},
		"sandbox_read_file", json.RawMessage(`{"path":"file"}`), nil)
	// Then
	require.Equal(t, "REQUEST_CANCELLED", result.Code)
	require.Zero(t, reads.Load())
}

func TestRun_whenCallExpiresDuringMetadataReadPreservesDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		daemon := infoDaemon{read: func(ctx context.Context, _ DoOptions) (*http.Response, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		// When
		result := Run(ctx, NewState(StateConfig{}), Env{Daemon: daemon, Grant: Grant{FS: true}},
			"sandbox_read_file", json.RawMessage(`{"path":"file"}`), nil)
		// Then
		require.Equal(t, "REQUEST_TIMEOUT", result.Code)
	})
}

func TestInfo_whenLastWaiterLeavesRequestIsCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		ended := make(chan error, 1)
		daemon := infoDaemon{read: func(ctx context.Context, _ DoOptions) (*http.Response, error) {
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			NewState(StateConfig{}).sandboxInfo(ctx, Env{Daemon: daemon})
			close(done)
		}()
		synctest.Wait()
		// When
		cancel()
		<-done
		// Then
		require.ErrorIs(t, <-ended, context.Canceled)
	})
}
