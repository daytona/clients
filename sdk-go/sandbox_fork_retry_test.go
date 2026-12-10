// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFork_whenRetryChangesSourceState(t *testing.T) {
	for _, tc := range []struct{ initial, settled string }{
		{"starting", "running"},
		{"pausing", "paused"},
		{"stopping", "stopped"},
	} {
		t.Run(tc.initial, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a source that settles while its fork submission retries.
				posts, sourceReads := 0, 0
				source := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/sandboxes/sbx":
						sourceReads++
						detail := sandboxFixture("sbx")
						detail["status"] = tc.initial
						if posts > 1 {
							detail["status"] = tc.settled
						}
						writeJSON(t, w, detail)
					case "/sandboxes/sbx/fork":
						posts++
						if posts == 1 {
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusConflict)
							writeJSON(t, w, map[string]string{"code": CodeSandboxTransitionInProgress})
							return
						}
						writeJSON(t, w, map[string]string{"id": "fork", "status": "pending"})
					case "/sandboxes/fork":
						detail := sandboxFixture("fork")
						detail["status"] = tc.settled
						writeJSON(t, w, detail)
					default:
						t.Errorf("unexpected request: %s", r.URL.Path)
					}
				})
				started := time.Now()
				// When forking with a readiness budget longer than the retry.
				fork, err := source.Fork(t.Context(), &ForkOptions{Wait: 10 * time.Second})
				// Then readiness completes immediately in the newly settled state.
				require.NoError(t, err)
				require.Equal(t, sandboxState(tc.settled), fork.State())
				require.Equal(t, time.Second, time.Since(started))
				require.Equal(t, 2, sourceReads)
			})
		})
	}
}

func TestForkKeepsOneKeyAcrossAttempts(t *testing.T) {
	for _, key := range []string{"", "fork Key:123"} {
		t.Run(key, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var keys []string
				source := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, http.MethodPost, r.Method)
					assert.Equal(t, "/sandboxes/sbx/fork", r.URL.Path)
					var body map[string]any
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					assert.Equal(t, map[string]any{"name": "copy"}, body)
					keys = append(keys, r.Header.Get("Idempotency-Key"))
					if len(keys) == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusConflict)
						writeJSON(t, w, map[string]string{"code": CodeSandboxTransitionInProgress})
						return
					}
					writeJSON(t, w, map[string]string{"id": "fork"})
				})
				fork, err := source.Fork(t.Context(), &ForkOptions{Name: "copy", Wait: NoWait, IdempotencyKey: key})
				require.NoError(t, err)
				require.Equal(t, "fork", fork.ID())
				_, err = source.Fork(t.Context(), &ForkOptions{Name: "copy", Wait: NoWait})
				require.NoError(t, err)
				require.Len(t, keys, 3)
				const uuidV4 = `^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`
				if key == "" {
					require.Regexp(t, uuidV4, keys[0])
				} else {
					require.Equal(t, key, keys[0])
				}
				require.Equal(t, keys[0], keys[1])
				require.Regexp(t, uuidV4, keys[2])
				require.NotEqual(t, keys[0], keys[2])
			})
		})
	}
}

func TestForkReplayReturnsTypedAPIErrors(t *testing.T) {
	for _, tt := range []struct {
		status int
		code   string
		want   error
	}{
		{http.StatusConflict, "CONFLICT", ErrConflict},
		{http.StatusGone, "GONE", ErrGone},
	} {
		t.Run(tt.code, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/source/fork": func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				writeJSON(t, w, map[string]string{"code": tt.code, "source": "DAYTONA_API"})
			}})
			source := newForkTestSource(t, fake)
			_, err := source.Fork(t.Context(), &ForkOptions{Wait: NoWait, IdempotencyKey: "replay"})
			require.ErrorIs(t, err, tt.want)
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, tt.code, detail.Code)
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestForkRejectsInvalidKeyBeforeRefreshingSource(t *testing.T) {
	fake := newFakeServer(t, nil)
	source := newForkTestSource(t, fake)
	_, err := source.Fork(t.Context(), &ForkOptions{IdempotencyKey: " padded "})
	require.ErrorIs(t, err, ErrBadRequest)
	require.ErrorContains(t, err, "IdempotencyKey")
	require.Empty(t, fake.requests())
}
