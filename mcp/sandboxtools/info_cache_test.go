// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

func TestInfoCache_whenParallelReadsExceedCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		release := make(chan struct{})
		daemon := infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
			<-release
			return infoResponse(`{"workDir":"/app"}`), nil
		}}
		state := NewState(StateConfig{CacheEntries: 1})
		var wg sync.WaitGroup
		for _, id := range []string{"first", "second", "third"} {
			wg.Go(func() { state.sandboxInfo(t.Context(), Env{SandboxID: id, Daemon: daemon}) })
		}
		synctest.Wait()
		// When
		close(release)
		wg.Wait()
		// Then
		require.Len(t, state.info, 1)
	})
}

func TestInfoCache_whenLeastRecentEntryIsEvicted(t *testing.T) {
	// Given
	var reads atomic.Int32
	daemon := infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
		reads.Add(1)
		return infoResponse(`{"workDir":"/app"}`), nil
	}}
	state := NewState(StateConfig{CacheEntries: 2})
	for _, id := range []string{"first", "second", "first", "third"} {
		state.sandboxInfo(t.Context(), Env{SandboxID: id, Daemon: daemon})
	}
	// When
	state.sandboxInfo(t.Context(), Env{SandboxID: "second", Daemon: daemon})
	// Then
	require.EqualValues(t, 4, reads.Load())
}
