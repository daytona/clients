// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWaitRetry_whenFallbackReturnsPermanent4xx_stopsImmediately(t *testing.T) {
	for _, mode := range []string{"closed", "unavailable"} {
		for _, status := range []int{400, 405, 408, 409, 410, 412, 413, 415, 422, 428} {
			t.Run(mode+"/"+strconv.Itoa(status), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given: enabled events with an unavailable subscription and a permanent read error.
					t.Setenv("DAYTONA_SANDBOX_EVENTS", "1")
					reads := 0
					sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
						reads++
						w.WriteHeader(status)
					})
					source := &waitTestSource{events: make(chan stateObservation)}
					if mode == "closed" {
						close(source.events)
					} else {
						source.events = nil
					}
					sandbox.client.stateSource = source
					began := time.Now()

					// When
					err := sandbox.Wait(t.Context(), nil)

					// Then: no backoff or retry turns a permanent 4xx into a wait timeout.
					var detail *Error
					require.ErrorAs(t, err, &detail)
					require.Equal(t, status, detail.StatusCode)
					require.Equal(t, 1, reads)
					require.Zero(t, time.Since(began))
				})
			})
		}
	}
}
