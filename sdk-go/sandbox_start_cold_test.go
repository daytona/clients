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

func TestStart_whenNoWait_requestsStartRegardlessOfCachedState(t *testing.T) {
	for _, state := range []string{
		"paused", "stopped", "running", "queued", "assigned", "booting", "stopping", "pausing",
		"deleting", "deleted", "failed", "lost", "future",
	} {
		for _, byID := range []bool{false, true} {
			t.Run(state+map[bool]string{false: "/handle", true: "/client"}[byID], func(t *testing.T) {
				// Given
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"POST /sandboxes/sbx/start": jsonHandler(t, map[string]string{}),
				})
				client := newTestClient(t, fake.Server)
				sandbox, err := client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				sandbox.info.State, sandbox.info.RawState = sandboxState(state), state
				opts := &LifecycleWaitOptions{Timeout: NoWait}
				// When
				if byID {
					err = client.Start(t.Context(), "sbx", opts)
				} else {
					err = sandbox.Start(t.Context(), opts)
				}
				// Then
				require.NoError(t, err)
				requests := fake.requests()
				require.Len(t, requests, 1)
				require.Equal(t, http.MethodPost, requests[0].Method)
				require.Equal(t, "/sandboxes/sbx/start", requests[0].Path)
			})
		}
	}
}

func TestStart_whenServerRefuses_returnsConflictWithoutFallback(t *testing.T) {
	for _, timeout := range []time.Duration{NoWait, time.Second} {
		for _, byID := range []bool{false, true} {
			t.Run(timeout.String()+map[bool]string{false: "/handle", true: "/client"}[byID], func(t *testing.T) {
				// Given
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"POST /sandboxes/sbx/start": func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusConflict)
						writeJSON(t, w, map[string]string{
							"code": "CONFLICT", "source": "API", "message": "start refused",
						})
					},
				})
				client := newTestClient(t, fake.Server)
				sandbox, err := client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				sandbox.info.State = SandboxStateStarting
				opts := &LifecycleWaitOptions{Timeout: timeout}
				// When
				if byID {
					err = client.Start(t.Context(), "sbx", opts)
				} else {
					err = sandbox.Start(t.Context(), opts)
				}
				// Then
				require.ErrorIs(t, err, ErrConflict)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Same(t, detail, err)
				require.Equal(t, 409, detail.StatusCode)
				require.Equal(t, CodeConflict, detail.Code)
				require.Equal(t, "API", detail.Source)
				require.Equal(t, "start refused", detail.Message)
				requests := fake.requests()
				require.Len(t, requests, 1)
				require.Equal(t, http.MethodPost, requests[0].Method)
				require.Equal(t, "/sandboxes/sbx/start", requests[0].Path)
			})
		}
	}
}

func TestStart_whenColdStartHasLaggingStoppedRead_keepsWaiting(t *testing.T) {
	for _, initial := range []string{"paused", "stopped", "booting"} {
		t.Run(initial, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the first read after acceptance still shows stopped.
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					reads++
					detail := sandboxFixture("sbx")
					switch reads {
					case 1:
						detail["status"] = initial
					case 2:
						detail["status"] = "stopped"
					}
					writeJSON(t, w, detail)
				})
				sandbox.info.State = sandboxState(initial)
				// When
				err := sandbox.Start(t.Context(), nil)
				// Then
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
				require.Equal(t, 3, reads)
			})
		})
	}
}

func TestStart_whenColdStartFails_usesSameTerminalStates(t *testing.T) {
	for _, initial := range []string{"paused", "stopped", "booting"} {
		for _, failed := range []string{"stopped", "paused", "failed"} {
			t.Run(initial+"/"+failed, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given: an accepted start never reaches running.
					accepted := false
					sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
						if r.Method == http.MethodPost {
							accepted = true
							w.WriteHeader(http.StatusNoContent)
							return
						}
						detail := sandboxFixture("sbx")
						detail["status"] = initial
						if accepted {
							detail["status"], detail["error"] = failed, "boot failed"
						}
						writeJSON(t, w, detail)
					})
					sandbox.info.State = sandboxState(initial)
					// When
					err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Second})
					// Then
					require.True(t, accepted)
					require.Equal(t, sandboxState(failed), sandbox.State())
					if failed == "failed" {
						var terminal *SandboxTerminalStateError
						require.ErrorAs(t, err, &terminal)
						require.Equal(t, "start", terminal.Operation)
						require.Equal(t, "failed", terminal.RawState)
						require.Equal(t, "boot failed", terminal.Reason)
					} else {
						require.ErrorIs(t, err, ErrRequestTimeout)
					}
				})
			})
		}
	}
}

func TestResume_whenServerAcceptsOrRefuses_preservesResumeRequest(t *testing.T) {
	for _, refused := range []bool{false, true} {
		for _, byID := range []bool{false, true} {
			t.Run(map[bool]string{false: "accepted", true: "refused"}[refused]+
				map[bool]string{false: "/handle", true: "/client"}[byID], func(t *testing.T) {
				// Given: Resume lets the API enforce paused-only support.
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"POST /sandboxes/sbx/resume": func(w http.ResponseWriter, _ *http.Request) {
						if refused {
							w.WriteHeader(http.StatusConflict)
							return
						}
						w.WriteHeader(http.StatusNoContent)
					},
				})
				client := newTestClient(t, fake.Server)
				sandbox, err := client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				opts := &LifecycleWaitOptions{Timeout: NoWait}
				// When
				if byID {
					err = client.Resume(t.Context(), "sbx", opts)
				} else {
					err = sandbox.Resume(t.Context(), opts)
				}
				// Then
				if refused {
					require.ErrorIs(t, err, ErrConflict)
				} else {
					require.NoError(t, err)
				}
				requests := fake.requests()
				require.Len(t, requests, 1)
				require.Equal(t, http.MethodPost, requests[0].Method)
				require.Equal(t, "/sandboxes/sbx/resume", requests[0].Path)
			})
		}
	}
}
