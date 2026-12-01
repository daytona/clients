// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWakeOnRequestCreate_whenSupplied_sendsBoolean(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, snapshot := range []bool{false, true} {
			t.Run(strconv.FormatBool(enabled)+"/snapshot="+strconv.FormatBool(snapshot), func(t *testing.T) {
				// Given
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"POST /sandboxes":               jsonHandler(t, json.RawMessage(`{"id":"sbx","status":"running"}`)),
					"POST /sandboxes/from-snapshot": jsonHandler(t, json.RawMessage(`{"id":"sbx","status":"running"}`)),
				})
				client := newTestClient(t, fake.Server)
				persistent := true
				policy := &LifecyclePolicyOptions{WakeOnRequest: &enabled}
				// When
				var err error
				if snapshot {
					_, err = client.CreateFromSnapshot(t.Context(), "snap", &CreateFromSnapshotOptions{LifecyclePolicy: policy})
				} else {
					_, err = client.Create(t.Context(), "", &CreateOptions{Persistent: &persistent, LifecyclePolicy: policy})
				}
				// Then
				require.NoError(t, err)
				var body struct {
					Policy struct {
						WakeOnRequest *bool `json:"wake_on_request"`
					} `json:"lifecycle_policy"`
				}
				require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
				require.Equal(t, &enabled, body.Policy.WakeOnRequest)
			})
		}
	}
}

func TestWakeOnRequestCreate_whenUnsupported_refusesBeforeRequest(t *testing.T) {
	enabled := true
	for name, call := range map[string]func(context.Context, *Client) error{
		"ephemeral linux": func(ctx context.Context, client *Client) error {
			_, err := client.Create(ctx, "", &CreateOptions{LifecyclePolicy: &LifecyclePolicyOptions{WakeOnRequest: &enabled}})
			return err
		},
		"macos": func(ctx context.Context, client *Client) error {
			_, err := client.CreateMacOS(ctx, "image", &CreateMacOSOptions{Persistent: &enabled, LifecyclePolicy: &LifecyclePolicyOptions{WakeOnRequest: &enabled}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, nil)
			client := newTestClient(t, fake.Server)
			// When
			err := call(t.Context(), client)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			var failure *Error
			require.ErrorAs(t, err, &failure)
			require.Equal(t, "SDK", failure.Source)
			require.Empty(t, fake.requests())
		})
	}
}

func TestWakeOnRequestUpdate_whenIdentityUnknown_refreshesBeforeMutation(t *testing.T) {
	for _, test := range []struct {
		name         string
		class        SandboxClass
		initialClass SandboxClass
		persistent   bool
		want         error
	}{
		{"persistent linux", SandboxClassLinux, "", true, nil},
		{"known linux unknown persistence", SandboxClassLinux, SandboxClassLinux, true, nil},
		{"ephemeral linux", SandboxClassLinux, "", false, ErrBadRequest},
		{"macos", SandboxClassMacOS, "", true, ErrBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			detail := sandboxFixture("sbx")
			detail["class"], detail["persistent"] = test.class, test.persistent
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx":                    jsonHandler(t, detail),
				"PATCH /sandboxes/sbx/lifecycle-policy": jsonHandler(t, json.RawMessage(`{"id":"sbx","lifecycle_policy":{"wake_on_request":true}}`)),
			})
			sandbox := newMutatorSandbox(t, fake)
			sandbox.info.Class, sandbox.info.Persistent = test.initialClass, nil
			enabled := true
			// When
			result, err := sandbox.UpdateLifecyclePolicy(t.Context(), &LifecyclePolicyOptions{WakeOnRequest: &enabled})
			// Then
			require.ErrorIs(t, err, test.want)
			require.Equal(t, http.MethodGet, fake.requests()[0].Method)
			if test.want != nil {
				require.Len(t, fake.requests(), 1)
				return
			}
			require.True(t, result.WakeOnRequest)
			require.True(t, sandbox.Info().LifecyclePolicy.WakeOnRequest)
			require.JSONEq(t, `{"wake_on_request":true}`, string(fake.requests()[1].Body))
		})
	}
}

func TestWakeOnRequestUpdate_whenFalse_allowsEphemeralSandbox(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"PATCH /sandboxes/sbx/lifecycle-policy": jsonHandler(t, json.RawMessage(`{"id":"sbx","lifecycle_policy":{"wake_on_request":false}}`)),
	})
	sandbox := newMutatorSandbox(t, fake)
	enabled := false
	// When
	policy, err := sandbox.UpdateLifecyclePolicy(t.Context(), &LifecyclePolicyOptions{WakeOnRequest: &enabled})
	// Then
	require.NoError(t, err)
	require.False(t, policy.WakeOnRequest)
	require.JSONEq(t, `{"wake_on_request":false}`, string(fake.requests()[0].Body))
}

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
