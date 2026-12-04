// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessOutput_whenCursorExpiredHasWrongStatusReturnsError(t *testing.T) {
	for _, status := range []int{400, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			// Given
			guest := &daemonError{Status: status, Code: "CURSOR_EXPIRED", FirstAvailableCursor: "floor"}
			calls := 0
			c := &call{env: Env{Daemon: infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
				calls++
				return nil, guest
			}}}}
			output := processOutput{cursor: logCursor{Version: 1, Mode: "next"}}
			// When
			err := output.fetchPage(t.Context(), c, "process")
			// Then
			require.ErrorIs(t, err, guest)
			require.Equal(t, 1, calls)
		})
	}
}

func TestProcessOutput_whenReplayCursorExpiredHasWrongStatusReturnsError(t *testing.T) {
	for _, status := range []int{400, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			// Given: a tail that needs a replay from its checkpoint.
			guest := &daemonError{Status: status, Code: "CURSOR_EXPIRED", FirstAvailableCursor: "floor"}
			c := &call{env: Env{Daemon: infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
				return nil, guest
			}}}}
			output := processOutput{cursor: logCursor{Version: 1, Mode: "next"}}
			output.window.checkpoint = &outputCheckpoint{cursor: logCursor{Version: 1, Mode: "next"}}
			output.window.omitted = 1
			output.window.tail = []outputSpan{{data: []byte("end of output")}}
			// When
			err := output.resolveTail(t.Context(), c, "process")
			// Then: the daemon's error is reported, not an expired range.
			require.ErrorIs(t, err, guest)
			require.False(t, output.truncatedHead)
			require.Len(t, output.window.tail, 1)
		})
	}
}

func TestProcessOutput_whenRetentionCursorsAlternateReturnsError(t *testing.T) {
	// Given: a daemon whose retention floor alternates between two cursors.
	floors := []string{"a", "b", "a", "b"}
	calls := 0
	c := &call{env: Env{Daemon: infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
		floor := floors[calls]
		calls++
		return nil, &daemonError{Status: 409, Code: "CURSOR_EXPIRED", FirstAvailableCursor: floor}
	}}}}
	output := processOutput{cursor: logCursor{Version: 1, Mode: "next"}}
	// When
	err := output.fetchPage(t.Context(), c, "process")
	// Then: the third floor repeats the first, and the read stops there.
	var local *localError
	require.ErrorAs(t, err, &local)
	require.Equal(t, "INVALID_RESPONSE", local.code)
	require.Equal(t, 3, calls)
}
