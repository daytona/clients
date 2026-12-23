// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTakeRead_decidesStalenessUnderTheHandleLock(t *testing.T) {
	// Given a handle and a read of it.
	sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
	detail := sandboxFixture("sbx")
	detail["status"], detail["version"] = "running", 8
	raw, err := json.Marshal(detail)
	require.NoError(t, err)
	observation, err := parseSandbox(raw)
	require.NoError(t, err)
	for _, verdict := range []bool{true, false} {
		// When the read is taken with a staleness rule.
		var held bool
		stale, takeErr := sandbox.takeRead(observation, func() bool {
			// Then the rule runs while the handle is locked, so no other
			// read lands between its verdict and the update.
			if sandbox.mu.TryLock() {
				sandbox.mu.Unlock()
			} else {
				held = true
			}
			return verdict
		})
		require.NoError(t, takeErr)
		require.Equal(t, verdict, stale)
		require.True(t, held)
	}
}

func TestRefreshWithin_whenANewerReadWasTaken_leavesItsState(t *testing.T) {
	// Given a handle that took a read at version 9.
	served := sandboxFixture("sbx")
	sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(t, w, served) })
	served["status"], served["version"], served["start_pending"] = "running", 9, false
	require.NoError(t, sandbox.Refresh(t.Context()))
	w, err := sandbox.newWait("restart", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)

	// When the in-place restart's read answers with an older version.
	served["status"], served["version"] = "starting", 8
	stale, err := sandbox.refreshWithin(t.Context(), w)

	// Then it is stale, and the handle keeps the newer state.
	require.NoError(t, err)
	require.True(t, stale)
	require.Equal(t, SandboxStateStarted, sandbox.State())
}
