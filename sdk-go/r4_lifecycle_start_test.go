// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStart_whenClosedAndOptionsInvalid_returnsClientClosed(t *testing.T) {
	// Given
	fake := newFakeServer(t, nil)
	client := newTestClient(t, fake.Server)
	sandbox, err := client.lifecycleSandbox("sbx")
	require.NoError(t, err)
	require.NoError(t, client.Close())
	// When
	err = sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: -5 * time.Second})
	// Then
	require.ErrorIs(t, err, ErrClientClosed)
	require.Empty(t, fake.requests())
}

func TestStart_whenNoWaitHasCachedTerminalState_returnsAcceptance(t *testing.T) {
	for _, status := range []string{"deleting", "deleted", "failed", "lost"} {
		t.Run(status, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/start": jsonHandler(t, map[string]string{}),
			})
			client := newTestClient(t, fake.Server)
			sandbox, err := client.lifecycleSandbox("sbx")
			require.NoError(t, err)
			sandbox.info.State, sandbox.info.RawState = sandboxState(status), status
			sandbox.info.Error = "stale failure"
			// When
			err = sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: NoWait})
			// Then
			require.NoError(t, err)
			require.Len(t, fake.requests(), 1)
			require.Equal(t, http.MethodPost, fake.requests()[0].Method)
		})
	}
}
