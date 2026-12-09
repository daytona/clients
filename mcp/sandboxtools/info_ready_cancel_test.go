// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// cancelOnInfoWait makes cancellation and completed metadata ready together,
// independently of which select branch the scheduler chooses.
type cancelOnInfoWait struct {
	context.Context
	cancel context.CancelFunc
}

func (c cancelOnInfoWait) Done() <-chan struct{} {
	c.cancel()
	return c.Context.Done()
}

func TestInfo_whenCompletionAndCancellationAreReadyReturnsCancellation(t *testing.T) {
	// Given
	state := NewState(StateConfig{})
	defer state.Close()
	env := Env{Daemon: infoDaemon{}}
	for range 100 {
		ready := make(chan struct{})
		close(ready)
		state.info[infoKey{}] = &infoEntry{ready: ready, value: sandboxInfo{directory: "/app", usable: true}}
		ctx, cancel := context.WithCancel(t.Context())
		// When
		info := state.sandboxInfo(cancelOnInfoWait{Context: ctx, cancel: cancel}, env)
		cancel()
		// Then
		require.ErrorIs(t, info.err, context.Canceled)
		require.Empty(t, info.directory)
	}
}
