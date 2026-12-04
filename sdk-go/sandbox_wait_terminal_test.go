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

func TestDelete_whenTerminalEventIsStale_aNotFoundReadDestroys(t *testing.T) {
	// Given: a live failed frame; the read that confirms it finds the sandbox
	// gone.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"DELETE /sandboxes/sbx": jsonHandler(t, map[string]string{}),
		"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	source := &waitTestSource{events: make(chan stateObservation, 4)}
	source.events <- stateObservation{State: SandboxStateError, RawState: "failed"}
	sandbox.client.stateSource = source
	// When
	err = sandbox.Delete(t.Context(), nil)
	// Then: the DELETE and one plain read.
	require.NoError(t, err)
	require.Equal(t, SandboxStateDestroyed, sandbox.State())
	require.Len(t, fake.requests(), 2)
	require.Equal(t, "/sandboxes/sbx", fake.requests()[1].Path)
	require.Empty(t, fake.requests()[1].Query)
}

func TestWait_whenDestroyedEvent_aTargetDecidesAndAnotherWaitReadsOnce(t *testing.T) {
	for _, test := range []struct {
		name   string
		target SandboxState
		read   string
		reads  int
	}{
		{"target", SandboxStateDestroyed, "", 0},
		{"confirmed", SandboxStateStarted, "deleted", 1},
		{"gone", SandboxStateStarted, "404", 1},
		{"refuted", SandboxStateStarted, "running", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: a live destroyed event. A terminal report is provisional
			// until the platform commits it: a wait whose target it is not
			// confirms it with one read.
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
				if test.read == "404" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				detail := sandboxFixture("sbx")
				detail["status"] = test.read
				writeJSON(t, w, detail)
			}})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			source := &waitTestSource{events: make(chan stateObservation, 1)}
			source.events <- stateObservation{State: SandboxStateDestroyed, RawState: "deleted"}
			sandbox.client.stateSource = source
			// When
			err = sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{test.target}})
			// Then
			switch test.name {
			case "target", "refuted":
				require.NoError(t, err)
			default:
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
				require.Equal(t, SandboxStateDestroyed, terminal.State)
				// The platform's wire status, not only the normalized state.
				require.Equal(t, "deleted", terminal.RawState)
			}
			require.Len(t, fake.requests(), test.reads)
			for _, request := range fake.requests() {
				require.Equal(t, "/sandboxes/sbx", request.Path)
				require.Empty(t, request.Query)
			}
		})
	}
}

func TestWait_whenTheSourceHeldDestroyed_aReadDecides(t *testing.T) {
	// Given: the source held destroyed when the wait registered; the one read
	// that confirms it shows the sandbox running.
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, sandboxFixture("sbx"))})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	source := &waitTestSource{events: make(chan stateObservation, 4)}
	source.events <- stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Held: true}
	sandbox.client.stateSource = source
	// When
	err = sandbox.Wait(t.Context(), nil)
	// Then: one plain read, and no snapshot asked for.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	require.Empty(t, source.resubscribes())
	require.Len(t, fake.requests(), 1)
	require.Empty(t, fake.requests()[0].Query)
}

func TestWait_whenNoWait_preservesCurrentObservation(t *testing.T) {
	// Given
	fake := newFakeServer(t, nil)
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: NoWait})
	// Then
	require.NoError(t, err)
	require.Equal(t, SandboxStateUnknown, sandbox.State())
	require.Empty(t, fake.requests())
}

func TestWait_whenDestroyedTargetStillExistsAt404_returnsNotFound(t *testing.T) {
	// Given: unlike Delete, plain Wait does not reinterpret a missing resource.
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{SandboxStateDestroyed}})
	// Then
	require.ErrorIs(t, err, ErrNotFound)
}

func TestWait_whenSilentSourceNeverReachesTarget_spendsFinalBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			detail := sandboxFixture("sbx")
			detail["status"] = "booting"
			writeJSON(t, w, detail)
		})
		sandbox.client.stateSource = &waitTestSource{events: make(chan stateObservation)}
		began := time.Now()
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Second})
		// Then
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Equal(t, time.Second, time.Since(began))
	})
}
