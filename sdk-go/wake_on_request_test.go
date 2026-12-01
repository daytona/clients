// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWakeOnRequestRead_whenMalformed_refusesDetailAndEcho(t *testing.T) {
	for _, raw := range []string{`{}`, `{"wake_on_request":null}`, `{"wake_on_request":1}`, `{"wake_on_request":"true"}`} {
		for _, reset := range []bool{false, true} {
			t.Run(raw+"/reset="+strconv.FormatBool(reset), func(t *testing.T) {
				// Given
				detail := sandboxFixture("sbx")
				detail["lifecycle_policy"] = json.RawMessage(raw)
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"GET /sandboxes/sbx": jsonHandler(t, detail),
					"POST /sandboxes/sbx/reset-idle-timer": jsonHandler(t, struct {
						ID     string          `json:"id"`
						Policy json.RawMessage `json:"lifecycle_policy"`
					}{"sbx", json.RawMessage(raw)}),
				})
				client := newTestClient(t, fake.Server)
				// When
				var err error
				if reset {
					_, err = newMutatorSandbox(t, fake).ResetIdleTimer(t.Context())
				} else {
					_, err = client.Get(t.Context(), "sbx", nil)
				}
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
				require.ErrorContains(t, err, "wake_on_request")
			})
		}
	}
}

func TestWakeOnRequestRead_whenReported_serializesCamelCase(t *testing.T) {
	// Given
	detail := sandboxFixture("sbx")
	detail["lifecycle_policy"] = json.RawMessage(`{"wake_on_request":true}`)
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
	client := newTestClient(t, fake.Server)
	// When
	sandbox, err := client.Get(t.Context(), "sbx", nil)
	// Then
	require.NoError(t, err)
	require.True(t, sandbox.Info().LifecyclePolicy.WakeOnRequest)
	encoded, encodeErr := json.Marshal(sandbox.ToJSON().LifecyclePolicy)
	require.NoError(t, encodeErr)
	require.JSONEq(t, `{"wakeOnRequest":true}`, string(encoded))
}
