// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWaitRetry_whenRateLimited_honorsRetryAfter(t *testing.T) {
	for _, mode := range []string{"closed", "unavailable"} {
		for _, hint := range []int{0, 2} {
			t.Run(mode+"/"+strconv.Itoa(hint), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given: six rate-limited reads with a retry hint before
					// reaching started, enough for the read back-off (200 ms
					// doubling to 5 s) to outgrow the batch spacing.
					t.Setenv("DAYTONA_SANDBOX_EVENTS", "1")
					var reads []time.Time
					source := &waitTestSource{events: make(chan stateObservation)}
					sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
						reads = append(reads, time.Now())
						if len(reads) <= 6 {
							w.Header().Set("Retry-After", strconv.Itoa(hint))
							w.WriteHeader(http.StatusTooManyRequests)
							return
						}
						writeJSON(t, w, sandboxFixture("sbx"))
					})
					switch mode {
					case "closed":
						close(source.events)
					case "unavailable":
						source.events = nil
					}
					sandbox.client.stateSource = source

					// When
					err := sandbox.Wait(t.Context(), nil)

					// Then: each retry waits out the largest of the batch
					// spacing, the server's retry hint and the read back-off,
					// which keeps growing.
					require.NoError(t, err)
					require.Len(t, reads, 7)
					backoff := time.Duration(0)
					for i := 1; i < len(reads); i++ {
						backoff = min(max(200*time.Millisecond, backoff*2), 5*time.Second)
						gap := reads[i].Sub(reads[i-1])
						require.Equal(t, max(batchMinInterval, time.Duration(hint)*time.Second, backoff), gap, i)
					}
				})
			})
		}
	}
}

func TestWaitRetry_whenRetryAfterExceedsBudget_stopsAtDeadline(t *testing.T) {
	for _, live := range []bool{false} {
		for _, callerDeadline := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				// Given: the server's retry hint exceeds both the hub share and the whole wait.
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads++
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(http.StatusTooManyRequests)
				})
				source := &waitTestSource{events: make(chan stateObservation)}
				if !live {
					close(source.events)
				}
				sandbox.client.stateSource = source
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if callerDeadline {
					var stop context.CancelFunc
					ctx, stop = context.WithTimeout(ctx, 8*time.Second)
					defer stop()
				}
				began := time.Now()

				// When
				err := sandbox.Wait(ctx, &WaitOptions{Timeout: 8 * time.Second})

				// Then: the wait deadline bounds RetryAfter; the server error is kept only as the SDK timeout's cause.
				require.Equal(t, 8*time.Second, time.Since(began))
				require.Equal(t, 1, reads)
				if callerDeadline {
					require.ErrorIs(t, err, context.DeadlineExceeded)
				} else {
					var timeout *Error
					require.ErrorAs(t, err, &timeout)
					require.Equal(t, CodeRequestTimeout, timeout.Code)
					var cause *Error
					require.ErrorAs(t, timeout.Err, &cause)
					require.Equal(t, http.StatusTooManyRequests, cause.StatusCode)
					require.Equal(t, time.Minute, cause.RetryAfter)
				}
			})
		}
	}
}
