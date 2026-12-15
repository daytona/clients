// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSandboxResources_whenRead_carriesBothUnitsAndCanBeReused(t *testing.T) {
	// Given
	detail := sandboxFixture("sbx")
	detail["memory_mib"], detail["disk_mib"] = 1537, 8193
	detail["memory_max_mib"], detail["disk_max_mib"] = 3073, 16385
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx": jsonHandler(t, detail),
		"POST /sandboxes":    jsonHandler(t, map[string]string{"id": "copy", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)
	sandbox, setupErr := client.Get(t.Context(), "sbx", nil)
	require.NoError(t, setupErr)
	resources := sandbox.Info().Resources
	// When
	_, err := client.Create(t.Context(), "", &CreateOptions{Wait: NoWait, Resources: &resources})
	// Then
	require.NoError(t, err)
	require.Equal(t, int64(1537), resources.MemoryMiB)
	require.Equal(t, int64(8193), resources.DiskMiB)
	require.Equal(t, int64(3073), *resources.MemoryMaxMiB)
	require.Equal(t, int64(16385), *resources.DiskMaxMiB)
	require.InDelta(t, 1537.0/1024, resources.MemoryGiB, 0)
	require.InDelta(t, 8193.0/1024, resources.DiskGiB, 0)
	require.InDelta(t, 3073.0/1024, *resources.MemoryMaxGiB, 0)
	require.InDelta(t, 16385.0/1024, *resources.DiskMaxGiB, 0)
	require.JSONEq(t, `{"wait_seconds":0,"cpu":1,"cores_max":2,"memory_mib":1537,"disk_mib":8193,
		"memory_max_mib":3073,"disk_max_mib":16385}`, string(fake.requests()[1].Body))
}

func TestSandboxToJSON_whenMaximaAreAbsent_omitsBothUnits(t *testing.T) {
	// Given
	detail := sandboxFixture("sbx")
	detail["memory_mib"], detail["disk_mib"] = 1537, 8193
	detail["disk_max_mib"] = nil
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
	sandbox, setupErr := newTestClient(t, fake.Server).Get(t.Context(), "sbx", nil)
	require.NoError(t, setupErr)
	// When
	encoded, err := json.Marshal(sandbox.ToJSON())
	// Then
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &fields))
	require.JSONEq(t, "1537", string(fields["memoryMib"]))
	require.JSONEq(t, "8193", string(fields["diskMib"]))
	for _, key := range []string{"memoryMax", "memoryMaxMib", "diskMax", "diskMaxMib"} {
		require.NotContains(t, fields, key)
	}
	require.Nil(t, sandbox.Info().Resources.MemoryMaxMiB)
	require.Nil(t, sandbox.Info().Resources.DiskMaxMiB)
}

func TestSandboxSnapshots_whenMiBMaximaAreMutated_keepHandleIndependent(t *testing.T) {
	// Given
	detail := sandboxFixture("sbx")
	detail["memory_max_mib"], detail["disk_max_mib"] = 3073, 16385
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
	sandbox, setupErr := newTestClient(t, fake.Server).Get(t.Context(), "sbx", nil)
	require.NoError(t, setupErr)
	info, snapshot := sandbox.Info(), sandbox.ToJSON()
	// When
	*info.Resources.MemoryMaxMiB, *info.Resources.DiskMaxMiB = 1, 2
	*snapshot.MemoryMaxMiB, *snapshot.DiskMaxMiB = 3, 4
	// Then
	require.Equal(t, int64(3073), *sandbox.Info().Resources.MemoryMaxMiB)
	require.Equal(t, int64(16385), *sandbox.Info().Resources.DiskMaxMiB)
}

func TestWait_whenBatchReadCarriesCapacity_updatesBothUnits(t *testing.T) {
	// Given
	detail := sandboxFixture("sbx")
	detail["memory_mib"], detail["disk_mib"] = 1537, 8193
	detail["memory_max_mib"], detail["disk_max_mib"] = 3073, 16385
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
	sandbox, setupErr := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, setupErr)
	// When
	err := sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{SandboxStateStarted}})
	// Then
	require.NoError(t, err)
	resources := sandbox.Info().Resources
	require.Equal(t, int64(1537), resources.MemoryMiB)
	require.Equal(t, int64(8193), resources.DiskMiB)
	require.Equal(t, int64(3073), *resources.MemoryMaxMiB)
	require.Equal(t, int64(16385), *resources.DiskMaxMiB)
	require.InDelta(t, 1537.0/1024, resources.MemoryGiB, 0)
	snapshot := sandbox.ToJSON()
	require.Equal(t, int64(3073), *snapshot.MemoryMaxMiB)
	require.Equal(t, int64(16385), *snapshot.DiskMaxMiB)
}

func TestRefresh_whenCapacityChanges_replacesBothUnits(t *testing.T) {
	// Given
	detail := sandboxFixture("sbx")
	detail["memory_mib"], detail["disk_mib"] = 1537, 8193
	detail["memory_max_mib"], detail["disk_max_mib"] = 3073, 16385
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
	client := newTestClient(t, fake.Server)
	sandbox, setupErr := client.newSandbox(sandboxInit{Info: SandboxInfo{
		ID: "sbx", Resources: Resources{MemoryMiB: 1024, DiskMiB: 2048},
	}})
	require.NoError(t, setupErr)
	// When
	err := sandbox.Refresh(t.Context())
	// Then
	require.NoError(t, err)
	resources := sandbox.Info().Resources
	require.Equal(t, int64(1537), resources.MemoryMiB)
	require.Equal(t, int64(8193), resources.DiskMiB)
	require.InDelta(t, 1537.0/1024, resources.MemoryGiB, 0)
	require.InDelta(t, 8193.0/1024, resources.DiskGiB, 0)
}
