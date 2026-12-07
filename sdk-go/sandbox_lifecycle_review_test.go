// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStart_whenAcceptanceConsumesBudget_doesNotRestartWaitBudget(t *testing.T) {
	for _, state := range []string{"stopped", "paused"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: accepting the mutation consumes most of the wait budget.
				posts := 0
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						posts++
						time.Sleep(750 * time.Millisecond)
						w.WriteHeader(http.StatusNoContent)
						return
					}
					reads++
					detail := sandboxFixture("sbx")
					detail["status"] = state
					writeJSON(t, w, detail)
				})
				sandbox.info.State = sandboxState(state)
				began := time.Now()
				// When
				err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Second})
				// Then
				require.ErrorIs(t, err, ErrRequestTimeout)
				require.Equal(t, time.Second, time.Since(began))
				require.Equal(t, 1, posts)
				require.Positive(t, reads)
			})
		})
	}
}

func TestWait_whenClosedAndOptionsInvalid_returnsClientClosed(t *testing.T) {
	for _, opts := range []*WaitOptions{
		{Timeout: -time.Second}, {Until: []SandboxState{}}, {Until: []SandboxState{"invalid"}},
	} {
		// Given
		fake := newFakeServer(t, nil)
		sandbox := newMutatorSandbox(t, fake)
		require.NoError(t, sandbox.client.Close())
		// When
		err := sandbox.Wait(t.Context(), opts)
		// Then
		require.ErrorIs(t, err, ErrClientClosed)
		require.Empty(t, fake.requests())
	}
}
