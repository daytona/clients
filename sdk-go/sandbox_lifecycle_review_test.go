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

func TestStart_whenAcceptanceIsDelayed_usesRemainingBudget(t *testing.T) {
	for _, state := range []string{"stopped", "paused"} {
		t.Run(state, func(t *testing.T) {
			for _, delay := range []time.Duration{750 * time.Millisecond, 2 * time.Second} {
				t.Run(delay.String(), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						// Given submission consumes the same budget as readiness.
						posts := 0
						reads := 0
						sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
							if r.Method == http.MethodPost {
								posts++
								time.Sleep(delay)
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
						require.Equal(t, max(delay, time.Second), time.Since(began))
						require.Equal(t, 1, posts)
						if delay < time.Second {
							require.Positive(t, reads)
						} else {
							require.Zero(t, reads)
						}
					})
				})
			}
		})
	}
}

func TestStart_whenTargetEventIsHeld_confirmsBeforeCompleting(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "held", false: "fresh"}[held], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the hub already holds started from before submission,
				// or reports a fresh target after the wait registers.
				var requests []string
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					requests = append(requests, r.Method)
					if r.Method == http.MethodPost {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					reads++
					detail := sandboxFixture("sbx")
					detail["status"] = []string{"stopped", "booting", "running"}[min(reads-1, 2)]
					writeJSON(t, w, detail)
				})
				// A held started may predate the request: the wait re-subscribes
				// the id, and the snapshot answering it (the sandbox still
				// stopped) and then a live event decide, with no read.
				source := &heldStateSource{
					watches: [][]stateObservation{{
						{State: SandboxStateStarted, RawState: "running", Held: held},
					}},
					answers: [][]stateObservation{{
						{State: SandboxStateStopped, RawState: "stopped", Version: 2},
						{State: SandboxStateStarted, RawState: "running", Version: 3},
					}},
				}
				sandbox.client.stateSource = source
				// When
				err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Second})
				// Then: the one request, and no read; a held target is
				// confirmed on the stream, a fresh one ends the wait at once.
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
				require.Equal(t, []string{"POST"}, requests)
				require.Zero(t, reads)
				if held {
					require.Equal(t, 1, source.resubscribes)
				} else {
					require.Zero(t, source.resubscribes)
				}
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
