// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func projectLifecycleFixture() json.RawMessage {
	return json.RawMessage(`{
		"policy":{
			"ephemeral":{"timeout_seconds":7200,"idle_timeout_seconds":null},
			"persistent":{"timeout_seconds":600,"on_timeout":"pause","idle_timeout_seconds":60,
				"on_idle_timeout":"stop","wake_on_request":true}},
		"effective":{
			"linux":{
				"ephemeral":{"timeout_seconds":3600,"on_timeout":"delete","timeout_source":"project",
					"timeout_capped":true,"idle_timeout_seconds":null,"on_idle_timeout":null,"wake_on_request":false},
				"persistent":{"timeout_seconds":600,"on_timeout":"pause","timeout_source":"future-source",
					"timeout_capped":false,"idle_timeout_seconds":60,"on_idle_timeout":"stop","wake_on_request":true}},
			"macos":{
				"ephemeral":{"timeout_seconds":3600,"on_timeout":"delete","timeout_source":"platform",
					"timeout_capped":false,"idle_timeout_seconds":null,"on_idle_timeout":null,"wake_on_request":false},
				"persistent":{"timeout_seconds":null,"on_timeout":null,"timeout_source":"none",
					"timeout_capped":false,"idle_timeout_seconds":null,"on_idle_timeout":null,"wake_on_request":false}}}}`)
}

func TestProjectLifecycleGet_whenJWT_usesLoginSessionAndConfiguredProject(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /projects/configured/lifecycle-policy": jsonHandler(t, projectLifecycleFixture()),
	})
	client := newTestClient(t, fake.Server, WithJWTToken("login-session"), WithProjectID("configured"))
	// When
	result, err := client.GetProjectLifecyclePolicy(t.Context(), "")
	// Then
	require.NoError(t, err)
	require.Len(t, fake.requests(), 1)
	require.Equal(t, "Bearer login-session", fake.requests()[0].Header.Get("Authorization"))
	require.Equal(t, 2*time.Hour, *result.Defaults.Ephemeral.Timeout)
	require.Nil(t, result.Defaults.Ephemeral.IdleTimeout)
	require.True(t, result.Defaults.Persistent.WakeOnRequest)
	require.Equal(t, 10*time.Minute, *result.Defaults.Persistent.Timeout)
	require.Equal(t, LifecycleActionPause, result.Defaults.Persistent.OnTimeout)
	require.Equal(t, time.Minute, *result.Defaults.Persistent.IdleTimeout)
	require.Equal(t, LifecycleActionStop, result.Defaults.Persistent.OnIdleTimeout)
	require.Equal(t, TimeoutSourceProject, result.Effective.Linux.Ephemeral.TimeoutSource)
	require.True(t, result.Effective.Linux.Ephemeral.TimeoutCapped)
	require.Equal(t, TimeoutSourceUnknown, result.Effective.Linux.Persistent.TimeoutSource)
	require.Equal(t, "future-source", result.Effective.Linux.Persistent.RawTimeoutSource)
	require.True(t, result.Effective.Linux.Persistent.WakeOnRequest)
	require.Equal(t, TimeoutSourcePlatform, result.Effective.MacOS.Ephemeral.TimeoutSource)
	require.Equal(t, TimeoutSourceNone, result.Effective.MacOS.Persistent.TimeoutSource)
	require.Nil(t, result.Effective.MacOS.Persistent.Timeout)
}

func TestProjectLifecycleUpdate_whenBlocksSupplied_preservesPatchStates(t *testing.T) {
	duration, enabled := 90*time.Second, false
	for _, test := range []struct {
		name string
		opts *ProjectLifecyclePolicyUpdate
		want string
	}{
		{"nil", nil, `{}`},
		{"empty", &ProjectLifecyclePolicyUpdate{}, `{}`},
		{"clear ephemeral", &ProjectLifecyclePolicyUpdate{ClearEphemeral: true}, `{"ephemeral":null}`},
		{"clear persistent", &ProjectLifecyclePolicyUpdate{ClearPersistent: true}, `{"persistent":null}`},
		{"empty replacements", &ProjectLifecyclePolicyUpdate{Ephemeral: &EphemeralLifecycleDefaults{}, Persistent: &PersistentLifecycleDefaultsUpdate{}}, `{"ephemeral":{},"persistent":{}}`},
		{"replace and clear", &ProjectLifecyclePolicyUpdate{
			ClearEphemeral: true, Persistent: &PersistentLifecycleDefaultsUpdate{
				Timeout: &duration, OnTimeout: LifecycleActionPause, IdleTimeout: &duration,
				OnIdleTimeout: LifecycleActionStop, WakeOnRequest: &enabled,
			},
		}, `{"ephemeral":null,"persistent":{"timeout_seconds":90,"on_timeout":"pause","idle_timeout_seconds":90,"on_idle_timeout":"stop","wake_on_request":false}}`},
		{"ephemeral", &ProjectLifecyclePolicyUpdate{Ephemeral: &EphemeralLifecycleDefaults{Timeout: &duration, IdleTimeout: &duration}}, `{"ephemeral":{"timeout_seconds":90,"idle_timeout_seconds":90}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"PATCH /projects/{project}/lifecycle-policy": jsonHandler(t, projectLifecycleFixture()),
			})
			client := newTestClient(t, fake.Server, WithJWTToken("login-session"), WithProjectID("configured"))
			// When
			result, err := client.UpdateProjectLifecyclePolicy(t.Context(), "other/project", test.opts)
			// Then
			require.NoError(t, err)
			require.True(t, result.Defaults.Persistent.WakeOnRequest)
			require.Len(t, fake.requests(), 1)
			request := fake.requests()[0]
			require.Equal(t, "/projects/other%2Fproject/lifecycle-policy", request.Path)
			require.Equal(t, "Bearer login-session", request.Header.Get("Authorization"))
			require.JSONEq(t, test.want, string(request.Body))
		})
	}
}

func TestProjectLifecycleUpdate_whenInvalid_refusesBeforeRequest(t *testing.T) {
	fraction := time.Second + 1
	negative := -time.Second
	for name, opts := range map[string]*ProjectLifecyclePolicyUpdate{
		"conflicting ephemeral":       {Ephemeral: &EphemeralLifecycleDefaults{}, ClearEphemeral: true},
		"conflicting persistent":      {Persistent: &PersistentLifecycleDefaultsUpdate{}, ClearPersistent: true},
		"fractional ephemeral":        {Ephemeral: &EphemeralLifecycleDefaults{Timeout: &fraction}},
		"fractional persistent":       {Persistent: &PersistentLifecycleDefaultsUpdate{IdleTimeout: &fraction}},
		"negative ephemeral timeout":  {Ephemeral: &EphemeralLifecycleDefaults{Timeout: &negative}},
		"negative ephemeral idle":     {Ephemeral: &EphemeralLifecycleDefaults{IdleTimeout: &negative}},
		"negative persistent timeout": {Persistent: &PersistentLifecycleDefaultsUpdate{Timeout: &negative}},
		"negative persistent idle":    {Persistent: &PersistentLifecycleDefaultsUpdate{IdleTimeout: &negative}},
		"invalid action":              {Persistent: &PersistentLifecycleDefaultsUpdate{OnTimeout: "future"}},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, nil)
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.UpdateProjectLifecyclePolicy(t.Context(), "project", opts)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.Empty(t, fake.requests())
		})
	}
}

func TestProjectLifecycle_whenProjectMissing_refusesBeforeRequest(t *testing.T) {
	for _, project := range []string{"", " ", ".", "..", "\xff"} {
		t.Run(project, func(t *testing.T) {
			for _, update := range []bool{false, true} {
				// Given
				fake := newFakeServer(t, nil)
				client := newTestClient(t, fake.Server)
				// When
				var err error
				if update {
					_, err = client.UpdateProjectLifecyclePolicy(t.Context(), project, nil)
				} else {
					_, err = client.GetProjectLifecyclePolicy(t.Context(), project)
				}
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
				require.Empty(t, fake.requests())
			}
		})
	}
}

func TestProjectLifecycle_whenAPIKey_returnsServerRefusal(t *testing.T) {
	for _, update := range []bool{false, true} {
		// Given
		fake := newFakeServer(t, map[string]http.HandlerFunc{
			"/": func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				writeJSON(t, w, json.RawMessage(`{"source":"DAYTONA_API","code":"FORBIDDEN","message":"login required"}`))
			},
		})
		client := newTestClient(t, fake.Server)
		// When
		var err error
		if update {
			_, err = client.UpdateProjectLifecyclePolicy(t.Context(), "project", nil)
		} else {
			_, err = client.GetProjectLifecyclePolicy(t.Context(), "project")
		}
		// Then
		require.ErrorIs(t, err, ErrForbidden)
		require.Len(t, fake.requests(), 1)
		require.NotEmpty(t, fake.requests()[0].Header.Get("Authorization"))
	}
}

func TestProjectLifecycle_whenCanceled_sendsNothing(t *testing.T) {
	// Given
	fake := newFakeServer(t, nil)
	client := newTestClient(t, fake.Server)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// When
	_, err := client.GetProjectLifecyclePolicy(ctx, "project")
	// Then
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, fake.requests())
}
