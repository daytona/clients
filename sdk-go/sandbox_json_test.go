// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

type sandboxJSONFixture struct {
	Detail          json.RawMessage `json:"detail"`
	HandleJSON      json.RawMessage `json:"handleJson"`
	GPUDetail       json.RawMessage `json:"gpuDetail"`
	GPUHandleJSON   json.RawMessage `json:"gpuHandleJson"`
	CreateResponses []struct {
		Call       string          `json:"call"`
		Source     string          `json:"source"`
		GPUType    string          `json:"gpuType"`
		Region     string          `json:"region"`
		KVM        *bool           `json:"kvm"`
		Response   json.RawMessage `json:"response"`
		HandleJSON json.RawMessage `json:"handleJson"`
	} `json:"createResponses"`
}

func readSandboxJSONFixture(t *testing.T) sandboxJSONFixture {
	t.Helper()
	data, err := os.ReadFile("../sdk-python/tests/fixtures/sandbox-handle-json.json")
	if errors.Is(err, os.ErrNotExist) && os.Getenv("DAYTONA_SDK_GO_REQUIRE_FIXTURES") == "" {
		t.Skip("shared fixture is absent from the published module")
	}
	require.NoError(t, err)
	var fixture sandboxJSONFixture
	require.NoError(t, json.Unmarshal(data, &fixture))
	return fixture
}

func TestSandboxToJSON_whenDetailRead_matchesSharedFixtureByteForByte(t *testing.T) {
	// Given
	fixture := readSandboxJSONFixture(t)
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx-ts": jsonHandler(t, fixture.Detail),
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.Get(t.Context(), "sbx-ts", nil)
	require.NoError(t, err)
	// When
	encoded, err := json.Marshal(sandbox.ToJSON())
	// Then: canonical bytes preserve every timestamp digit and omission, and a
	// reported zero GPU count stays a count.
	require.NoError(t, err)
	require.NotNil(t, sandbox.Info().GPUCount)
	require.Equal(t, 0, *sandbox.Info().GPUCount)
	require.Empty(t, sandbox.Info().GPUType)
	want := sandboxJSONWithMiBCapacity(t, fixture.HandleJSON, fixture.Detail)
	require.Equal(t, canonicalSandboxJSON(t, want), canonicalSandboxJSON(t, encoded))
	var restored SandboxHandleJSON
	require.NoError(t, json.Unmarshal(encoded, &restored))
	roundTrip, err := json.Marshal(restored)
	require.NoError(t, err)
	require.Equal(t, encoded, roundTrip)
}

func TestSandboxToJSON_whenGPUSandboxRead_matchesSharedFixtureByteForByte(t *testing.T) {
	// Given
	fixture := readSandboxJSONFixture(t)
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx-gpu": jsonHandler(t, fixture.GPUDetail),
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.Get(t.Context(), "sbx-gpu", nil)
	require.NoError(t, err)
	// When
	encoded, err := json.Marshal(sandbox.ToJSON())
	// Then
	require.NoError(t, err)
	require.Equal(t, SandboxClassGPU, sandbox.Info().Class)
	require.NotNil(t, sandbox.Info().GPUCount)
	require.Equal(t, 1, *sandbox.Info().GPUCount)
	require.Equal(t, GPUTypeH100, sandbox.Info().GPUType)
	want := sandboxJSONWithMiBCapacity(t, fixture.GPUHandleJSON, fixture.GPUDetail)
	require.Equal(t, canonicalSandboxJSON(t, want), canonicalSandboxJSON(t, encoded))
}

// Extend older shared fixtures from their API inputs, independently of the
// SDK output, while the language implementations migrate in parallel.
func sandboxJSONWithMiBCapacity(t *testing.T, expected, detail json.RawMessage) json.RawMessage {
	t.Helper()
	var snapshot, input map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(expected, &snapshot))
	require.NoError(t, json.Unmarshal(detail, &input))
	for _, axis := range []struct{ gib, mib, wire string }{
		{"memory", "memoryMib", "memory_mib"},
		{"memoryMax", "memoryMaxMib", "memory_max_mib"},
		{"disk", "diskMib", "disk_mib"},
		{"diskMax", "diskMaxMib", "disk_max_mib"},
	} {
		if _, exists := snapshot[axis.mib]; exists {
			continue
		}
		if _, exists := snapshot[axis.gib]; exists {
			snapshot[axis.mib] = input[axis.wire]
		}
	}
	encoded, err := json.Marshal(snapshot)
	require.NoError(t, err)
	return encoded
}

func TestSandboxToJSON_whenCreateDoesNotWait_matchesSharedFixture(t *testing.T) {
	fixture := readSandboxJSONFixture(t)
	for _, test := range fixture.CreateResponses {
		t.Run(test.Call+"/"+test.Source, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes":               jsonHandler(t, test.Response),
				"POST /sandboxes/from-snapshot": jsonHandler(t, test.Response),
				"POST /sandboxes/macos":         jsonHandler(t, test.Response),
				"POST /sandboxes/gpu":           jsonHandler(t, test.Response),
			})
			client := newTestClient(t, fake.Server)
			var sandbox *Sandbox
			var err error
			switch test.Call {
			case "create":
				sandbox, err = client.Create(t.Context(), test.Source, &CreateOptions{Wait: NoWait, Region: test.Region, KVM: test.KVM})
			case "createFromSnapshot":
				sandbox, err = client.CreateFromSnapshot(t.Context(), test.Source, &CreateFromSnapshotOptions{Wait: NoWait})
			case "createMacos":
				sandbox, err = client.CreateMacOS(t.Context(), test.Source, &CreateMacOSOptions{Wait: NoWait})
			case "createGpu":
				sandbox, err = client.CreateGPU(t.Context(), test.Source, &CreateGPUOptions{
					Wait: NoWait, Region: test.Region, GPUType: []GPUType{GPUType(test.GPUType)},
				})
			default:
				t.Fatalf("unknown fixture operation %q", test.Call)
			}
			require.NoError(t, err)
			// When
			encoded, err := json.Marshal(sandbox.ToJSON())
			// Then
			require.NoError(t, err)
			require.Equal(t, canonicalSandboxJSON(t, test.HandleJSON), canonicalSandboxJSON(t, encoded))
			require.Len(t, fake.requests(), 1)
		})
	}
}

func canonicalSandboxJSON(t *testing.T, data []byte) string {
	t.Helper()
	var value map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &value))
	// Recurse through objects; arrays are not present in SandboxHandleJSON.
	for key, raw := range value {
		if len(raw) > 0 && raw[0] == '{' {
			value[key] = json.RawMessage(canonicalSandboxJSON(t, raw))
		}
	}
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return string(encoded)
}

func TestSandboxToJSON_writesReadTimestampsVerbatimAndOmitsAbsentOnes(t *testing.T) {
	// Given: a detail with a nanosecond creation time, an offset update time,
	// no start time and a null stop time.
	detail := map[string]any{
		"id": "sbx", "class": "linux", "status": "running", "name": "sbx", "cpu": 1, "cores_max": 1,
		"memory_mib": 1024, "disk_mib": 1024, "port_map": []any{}, "region_id": "r1",
		"created_at": "2026-01-02T03:04:05.123456789Z", "updated_at": "2026-01-02T04:00:00+01:00",
		"stopped_at": nil,
	}
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.Get(t.Context(), "sbx", nil)
	require.NoError(t, err)
	// When
	snapshot := sandbox.ToJSON()
	encoded, err := json.Marshal(snapshot)
	require.NoError(t, err)
	// Then
	require.Equal(t, "2026-01-02T03:04:05.123456789Z", snapshot.CreatedAt)
	require.Equal(t, "2026-01-02T04:00:00+01:00", snapshot.UpdatedAt)
	var keys map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &keys))
	require.NotContains(t, keys, "startedAt")
	require.NotContains(t, keys, "stoppedAt")
	require.Equal(t, 2026, sandbox.Info().CreatedAt.Year())
	require.Len(t, fake.requests(), 1)
}
