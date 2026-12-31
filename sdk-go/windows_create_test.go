// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Windows creation: POST /sandboxes/windows and the windows sandbox class.
// Mirrors sdk-python/tests/test_windows_create.py.

var windowsCreated = map[string]any{"id": "sbx", "status": "running", "wait_cap_seconds": 3}

func TestCreateWindows_sendsEveryOption(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/windows": jsonHandler(t, windowsCreated)})
	client := newTestClient(t, fake.Server)
	cpuMax, memoryMax, diskMax := 4.0, int64(16384), int64(131072)
	persistent, spot, createTimeout := true, true, 30*time.Minute
	// When
	sandbox, err := client.CreateWindows(t.Context(), "img_win", &CreateWindowsOptions{
		Name: "desk", Env: map[string]string{"MODE": "test"}, Labels: map[string]string{"team": "qa"},
		Resources: &Resources{
			CPU: 2, CPUMax: &cpuMax, MemoryMiB: 8192, MemoryMaxMiB: &memoryMax, DiskMiB: 65536, DiskMaxMiB: &diskMax,
		},
		Ports: []PortMapping{{Port: 8080}}, Secrets: []string{"API_TOKEN"}, Spot: &spot, Persistent: &persistent,
		LifecyclePolicy:    &LifecyclePolicyOptions{Timeout: time.Hour, OnTimeout: LifecycleActionPause},
		ClearNetworkPolicy: true, Region: "win-region", CreateTimeout: &createTimeout,
	})
	// Then
	require.NoError(t, err)
	request := fake.requests()[0]
	require.JSONEq(t, `{"image":"img_win","name":"desk","env":{"MODE":"test"},"labels":{"team":"qa","name":"desk"},
		"cpu":2,"cores_max":4,"memory_mib":8192,"memory_max_mib":16384,"disk_mib":65536,"disk_max_mib":131072,
		"ports":[{"port":8080,"proto":"tcp"}],"secrets":["API_TOKEN"],"spot":true,"persistent":true,
		"lifecycle_policy":{"timeout_seconds":3600,"on_timeout":"pause"},"network_policy":null,
		"region_id":"win-region","wait_seconds":60,"create_timeout_seconds":1800}`, string(request.Body))
	require.Equal(t, "win-region", request.Header.Get("X-Daytona-Region"))
	require.Equal(t, "name:desk", request.Header.Get("Idempotency-Key"))
	require.Equal(t, SandboxClassWindows, sandbox.Info().Class)
	require.True(t, *sandbox.Info().Persistent)
}

func TestCreateWindows_withoutAccessReturnsFeatureNotEnabled(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/windows": errorHandler(t, http.StatusForbidden, map[string]any{
			"code": "FEATURE_NOT_ENABLED", "source": "DAYTONA_API", "message": "nope",
		}),
	})
	// When
	_, err := newTestClient(t, fake.Server).CreateWindows(t.Context(), "win2025", nil)
	// Then
	require.ErrorIs(t, err, ErrFeatureNotEnabled)
}

func TestCreateWindows_refusesBadOptionsBeforeAnyRequest(t *testing.T) {
	persistent, wake, cpuMax := true, true, 1.25
	for name, options := range map[string]CreateWindowsOptions{
		"stop ephemeral":  {LifecyclePolicy: &LifecyclePolicyOptions{Timeout: time.Hour, OnTimeout: LifecycleActionStop}},
		"pause ephemeral": {LifecyclePolicy: &LifecyclePolicyOptions{Timeout: time.Hour, OnTimeout: LifecycleActionPause}},
		"wake on request": {Persistent: &persistent, LifecyclePolicy: &LifecyclePolicyOptions{WakeOnRequest: &wake}},
		"cpu max":         {Resources: &Resources{CPUMax: &cpuMax}},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{})
			// When
			_, err := newTestClient(t, fake.Server).CreateWindows(t.Context(), "win2025", &options)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.Empty(t, fake.requests())
		})
	}
}
