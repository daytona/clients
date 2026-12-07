// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestWaitForSandbox_startPassesPausedStoppingAndStopped_beforeTheBoot(t *testing.T) {
	// Given a paused macOS cold start: its stop shows first, then the boot.
	states := []string{"paused", "stopping", "stopped", "pending", "running"}
	var read atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i := int(read.Add(1)) - 1
		if i >= len(states) {
			i = len(states) - 1
		}
		_, _ = fmt.Fprintf(w, `{"id":"sbx","status":%q}`, states[i])
	}))
	defer srv.Close()
	client := api.New(srv.URL, "fixture", "test")

	// When a start waits for running.
	got, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: time.Minute, AllowInitialStopped: true})

	// Then it reaches running.
	require.NoError(t, err)
	require.Equal(t, "running", string(got.V.Status))
}

func TestWaitForSandbox_startFails_whenItRestsAfterTheBootBegan(t *testing.T) {
	for _, rest := range []string{"stopped", "paused"} {
		t.Run(rest, func(t *testing.T) {
			requireStartConflict(t, []string{"stopped", "pending", rest}, rest)
		})
	}
}

func requireStartConflict(t *testing.T, states []string, rest string) {
	t.Helper()
	var read atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i := int(read.Add(1)) - 1
		if i >= len(states) {
			i = len(states) - 1
		}
		_, _ = fmt.Fprintf(w, `{"id":"sbx","status":%q}`, states[i])
	}))
	defer srv.Close()
	client := api.New(srv.URL, "fixture", "test")

	// When a start waits for running.
	_, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: time.Minute, AllowInitialStopped: true})

	// Then resting after progress is a conflict.
	require.ErrorContains(t, err, "reached "+rest+", not running")
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
}
