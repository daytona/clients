// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapacity_whenAdmittedRetryLosesItsResponse(t *testing.T) {
	for _, outcome := range []string{"dropped", "request timeout", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a capacity refusal, then an admitted POST that becomes
				// uncertain only after the SDK retry window has elapsed.
				posts := 0
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				sandbox := virtualWaitSandbox(t, nil)
				sandbox.client.config.timeout = 10 * time.Second
				sandbox.client.http.Transport = waitRetryTransport(func(r *http.Request) (*http.Response, error) {
					posts++
					if posts == 1 {
						return waitTestTransport{handler: func(w http.ResponseWriter, _ *http.Request) {
							capacityRefusal(t, w, 503, CodeServiceUnavailable)
						}}.RoundTrip(r)
					}
					switch outcome {
					case "dropped":
						<-time.After(3 * time.Second)
						return nil, errors.New("connection dropped")
					case "request timeout":
						<-r.Context().Done()
						return nil, r.Context().Err()
					case "cancelled":
						<-time.After(3 * time.Second)
						cancel()
						return nil, ctx.Err()
					default:
						panic("unknown test outcome")
					}
				})
				// When the retry has its ordinary request timeout, not two seconds.
				created, err := sandbox.client.Create(ctx, "", &CreateOptions{Wait: 2 * time.Second, IdempotencyKey: "same-key"})
				// Then its uncertain outcome and recovery key survive, never the 503.
				require.Nil(t, created)
				require.Equal(t, 2, posts)
				require.NotErrorIs(t, err, ErrServiceUnavailable)
				if outcome == "request timeout" {
					var failure *SandboxCreateRequestTimeoutError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, "same-key", failure.IdempotencyKey)
				} else {
					var failure *SandboxCreateConnectionError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, "same-key", failure.IdempotencyKey)
					if outcome == "cancelled" {
						require.ErrorIs(t, err, context.Canceled)
					}
				}
			})
		})
	}
}

func TestCapacity_whenAnotherOperationIsRefused(t *testing.T) {
	for _, action := range []string{"stop", "pause", "restart", "delete", "read", "image build"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a 503 on an operation outside the safe capacity policy.
				calls := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					calls++
					capacityRefusal(t, w, 503, CodeServiceUnavailable)
				})
				// When that operation is submitted.
				var err error
				switch action {
				case "stop":
					err = sandbox.Stop(t.Context(), nil)
				case "pause":
					err = sandbox.Pause(t.Context(), nil)
				case "restart":
					err = sandbox.Restart(t.Context(), nil)
				case "delete":
					err = sandbox.Delete(t.Context(), nil)
				case "read":
					err = sandbox.Refresh(t.Context())
				case "image build":
					_, err = sandbox.client.CreateFromBuild(t.Context(), NewImageBuilder("alpine"), nil)
				}
				// Then the request is not silently replayed.
				require.ErrorIs(t, err, ErrServiceUnavailable)
				require.Equal(t, 1, calls)
			})
		})
	}
}

func TestCapacity_whenCancellationCoincidesWithRefusal(t *testing.T) {
	for _, wait := range []time.Duration{NoWait, time.Second, WaitForever} {
		for _, status := range []int{400, 503} {
			t.Run(wait.String()+"/"+strconv.Itoa(status), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given cancellation at the same time as a refusal.
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					posts := 0
					sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
						posts++
						capacityRefusal(t, w, status, CodeServiceUnavailable)
						cancel()
					})
					// When even a short budget cannot admit another attempt.
					_, err := sandbox.client.Create(ctx, "", &CreateOptions{Wait: wait})
					// Then caller cancellation wins over the refusal and no retry occurs.
					require.ErrorIs(t, err, context.Canceled)
					require.Equal(t, 1, posts)
				})
			})
		}
	}
}

func TestCapacity_whenAcceptanceOutlastsBudgetKeepsHandle(t *testing.T) {
	for _, refuses := range []bool{false, true} {
		t.Run(strconv.FormatBool(refuses), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a successful first POST or retry whose response is slow.
				posts := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, http.MethodPost, r.Method, "spent budget must not start readiness")
					posts++
					if refuses && posts == 1 {
						capacityRefusal(t, w, 503, CodeServiceUnavailable)
						return
					}
					<-time.After(3 * time.Second)
					writeJSON(t, w, map[string]string{"id": "accepted", "status": "pending"})
				})
				// When the response arrives after the two-second SDK budget.
				created, err := sandbox.client.Create(t.Context(), "", &CreateOptions{Wait: 2 * time.Second})
				// Then the accepted handle survives even though readiness has no time.
				require.NoError(t, err)
				require.NotNil(t, created)
				require.Equal(t, "accepted", created.ID())
				require.Equal(t, SandboxStateCreating, created.State())
				want := 1
				if refuses {
					want = 2
				}
				require.Equal(t, want, posts)
			})
		})
	}
}
