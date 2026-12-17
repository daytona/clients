// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	wire "go.daytona.com/sdk/v2/internal/gen/api"
)

// GPU creation: POST /sandboxes/gpu, GPUType, the GPUCount / GPUType options
// and the GPUCount / GPUType reads. Mirrors sdk-python/tests/test_gpu_create.py.

var gpuCreated = map[string]any{"id": "sbx", "status": "running", "wait_cap_seconds": 3}

// sparkDetail is a DGX Spark (GB10) sandbox as the API reports it: class
// linux, one GPU of type gb10.
func sparkDetail(id string) map[string]any {
	detail := sandboxFixture(id)
	detail["region_id"], detail["gpu_count"], detail["gpu_type"] = "spark-region", 1, "gb10"
	return detail
}

// gpuDetail is a sandbox with one passed-through H100.
func gpuDetail(id string) map[string]any {
	detail := sandboxFixture(id)
	detail["class"], detail["region_id"], detail["gpu_count"], detail["gpu_type"] = "gpu", "gpu-region", 1, "h100"
	return detail
}

func errorHandler(t *testing.T, status int, body map[string]any) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("write fake JSON: %v", err)
		}
	}
}

func gpuRequestBody(t *testing.T, fake *fakeServer) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
	return body
}

func TestCreateGPU_postsTheGPURouteWithOneGPUByDefault(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/gpu": jsonHandler(t, gpuCreated)})
	client := newTestClient(t, fake.Server)
	// When
	sandbox, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{Region: "gpu-region"})
	// Then
	require.NoError(t, err)
	require.JSONEq(t, `{"image":"img_abc","region_id":"gpu-region","gpu":1,"wait_seconds":60}`, string(fake.requests()[0].Body))
	require.Equal(t, "gpu-region", fake.requests()[0].Header.Get("X-Daytona-Region"))
	// The class depends on the type the API picked: unknown until a read reports it.
	require.Equal(t, SandboxClass(""), sandbox.Info().Class)
	require.Empty(t, sandbox.Info().RawClass)
	require.Nil(t, sandbox.Info().GPUCount)
	require.Empty(t, sandbox.Info().GPUType)
	// Never persistent, which the request fixes (its body has no such field).
	require.NotNil(t, sandbox.Info().Persistent)
	require.False(t, *sandbox.Info().Persistent)
}

func TestCreateGPU_sendsGPUCountAndType(t *testing.T) {
	for _, tc := range []struct {
		name  string
		types []GPUType
		wire  string
	}{
		{"constant", []GPUType{GPUTypeGB10}, `"gb10"`},
		// Open: a type this SDK does not list is sent unchanged.
		{"open", []GPUType{"future-gpu"}, `"future-gpu"`},
		{"preference", []GPUType{GPUTypeGB10, "h100"}, `["gb10","h100"]`},
		{"reversed", []GPUType{GPUTypeH100, GPUTypeGB10}, `["h100","gb10"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/gpu": jsonHandler(t, gpuCreated)})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{GPUType: tc.types, GPUCount: 2})
			// Then
			require.NoError(t, err)
			var body map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
			require.JSONEq(t, "2", string(body["gpu"]))
			require.JSONEq(t, tc.wire, string(body["gpu_type"]))
		})
	}
}

func TestCreateGPU_leavesCountsAndTypesToTheAPI(t *testing.T) {
	for name, options := range map[string]CreateGPUOptions{
		"negative count": {GPUCount: -1},
		"count above":    {GPUCount: 9},
		"empty list":     {GPUType: []GPUType{}},
		"empty name":     {GPUType: []GPUType{""}},
	} {
		t.Run(name, func(t *testing.T) {
			// Given: no client-side GPU rules; the API owns them and its 400 explains them.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/gpu": errorHandler(t, http.StatusBadRequest, map[string]any{
					"code": "BAD_REQUEST", "message": "unknown gpu_type; valid types: gb10",
				}),
			})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.CreateGPU(t.Context(), "img_abc", &options)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "valid types: gb10")
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestCreateGPU_sendsAnEmptyTypeListAsAList(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/gpu": jsonHandler(t, gpuCreated)})
	client := newTestClient(t, fake.Server)
	// When
	_, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{GPUType: []GPUType{}, Wait: NoWait})
	// Then
	require.NoError(t, err)
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
	require.JSONEq(t, "[]", string(body["gpu_type"]))
}

func TestCreateGPU_returnsTheTypedAPIErrors(t *testing.T) {
	for _, tc := range []struct {
		status   int
		code     string
		sentinel error
	}{
		{http.StatusForbidden, "FEATURE_NOT_ENABLED", ErrFeatureNotEnabled},
		{http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", ErrServiceUnavailable},
	} {
		t.Run(tc.code, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/gpu": errorHandler(t, tc.status, map[string]any{
					"code": tc.code, "source": "DAYTONA_API", "message": "nope",
				}),
			})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{GPUType: []GPUType{GPUTypeGB10}})
			// Then
			require.ErrorIs(t, err, tc.sentinel)
		})
	}
}

func TestGPUType_isAnOpenString(t *testing.T) {
	require.Equal(t, "gb10", string(GPUTypeGB10))
	require.Equal(t, "h100", string(GPUTypeH100))
	require.Equal(t, "rtx-pro-6000", string(GPUTypeRTXPro6000))
}

func TestGPUType_namesEveryContractValue(t *testing.T) {
	// The named constants are the contract's GpuType values, no more, no fewer.
	named := []GPUType{GPUTypeGB10, GPUTypeH100, GPUTypeRTXPro6000}
	for _, value := range named {
		require.True(t, wire.GpuType(value).Valid(), value)
	}
	data, err := os.ReadFile("../contract/api-openapi.json")
	if errors.Is(err, os.ErrNotExist) && os.Getenv("DAYTONA_SDK_GO_REQUIRE_FIXTURES") == "" {
		t.Skip("GPU type drift requires the repository's contract fixture")
	}
	require.NoError(t, err)
	var contract struct {
		Components struct {
			Schemas struct {
				GpuType struct {
					Enum []GPUType `json:"enum"`
				} `json:"GpuType"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(data, &contract))
	require.ElementsMatch(t, contract.Components.Schemas.GpuType.Enum, named)
}

func TestGet_readsTheGPUType(t *testing.T) {
	for name, tc := range map[string]struct {
		value    any
		absent   bool
		expected GPUType
	}{
		"h100":         {value: "h100", expected: GPUTypeH100},
		"gb10":         {value: "gb10", expected: GPUTypeGB10},
		"rtx-pro-6000": {value: "rtx-pro-6000", expected: GPUTypeRTXPro6000},
		// Open: a type this SDK does not list is kept as reported.
		"unlisted": {value: "future-gpu", expected: "future-gpu"},
		// Absent: no GPUs, or a GPU sandbox not placed on a machine yet.
		"absent": {absent: true},
		"null":   {value: nil},
		// An empty type names no type.
		"empty": {value: ""},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			detail := gpuDetail("sbx")
			if tc.absent {
				delete(detail, "gpu_type")
			} else {
				detail["gpu_type"] = tc.value
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
			client := newTestClient(t, fake.Server)
			// When
			sandbox, err := client.Get(t.Context(), "sbx", nil)
			// Then
			require.NoError(t, err)
			require.Equal(t, tc.expected, sandbox.Info().GPUType)
			require.Equal(t, tc.expected, sandbox.ToJSON().GPUType)
			encoded, err := json.Marshal(sandbox.ToJSON())
			require.NoError(t, err)
			var keys map[string]any
			require.NoError(t, json.Unmarshal(encoded, &keys))
			_, written := keys["gpuType"]
			require.Equal(t, tc.expected != "", written)
		})
	}
}

func TestGet_whenGPUTypeIsNotAString_isAMalformedResponse(t *testing.T) {
	for name, value := range map[string]any{"number": 10, "bool": true, "list": []any{"h100"}, "object": map[string]any{"type": "h100"}} {
		t.Run(name, func(t *testing.T) {
			// Given
			detail := gpuDetail("sbx")
			detail["gpu_type"] = value
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.Get(t.Context(), "sbx", nil)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "gpu_type")
		})
	}
}

func TestWait_whenABatchedReadCarriesTheGPUType_takesIt(t *testing.T) {
	for name, tc := range map[string]struct {
		value    any
		omitted  bool
		expected GPUType
	}{
		"carried": {value: "gb10", expected: GPUTypeGB10},
		// Omitted or null: batch-wait items leave it out; the handle keeps its own.
		"omitted": {omitted: true, expected: GPUTypeH100},
		"null":    {value: nil, expected: GPUTypeH100},
		// Carried empty: no type, which clears the handle's.
		"empty": {value: "", expected: ""},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a handle that knows its GPU type, and a batched wait read.
			starting := gpuDetail("sbx")
			starting["status"] = "starting"
			item := gpuDetail("sbx")
			delete(item, "toolbox_proxy_url")
			if tc.omitted {
				delete(item, "gpu_type")
			} else {
				item["gpu_type"] = tc.value
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx":        jsonHandler(t, starting),
				"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
			})
			client := newTestClient(t, fake.Server)
			sandbox, err := client.Get(t.Context(), "sbx", nil)
			require.NoError(t, err)
			require.Equal(t, GPUTypeH100, sandbox.Info().GPUType)
			// When the wait is decided by the batched read.
			require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second}))
			// Then
			require.Equal(t, SandboxStateStarted, sandbox.Info().State)
			require.Equal(t, tc.expected, sandbox.Info().GPUType)
		})
	}
}

func TestListAndSearch_readTheGPUTypeOfEachItem(t *testing.T) {
	// Given
	cpu := sandboxFixture("sbx-cpu")
	page := map[string]any{
		"sandboxes": []any{gpuDetail("sbx-h100"), sparkDetail("sbx-spark"), cpu},
		"total":     3, "total_relation": "eq",
	}
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/search": jsonHandler(t, page)})
	client := newTestClient(t, fake.Server)
	// When: List reads the search route too.
	listed, listErr := client.List(t.Context(), nil)
	found, searchErr := client.Search(t.Context(), &SearchSandboxesOptions{Classes: []SandboxClass{SandboxClassGPU}})
	// Then
	require.NoError(t, listErr)
	require.NoError(t, searchErr)
	for _, items := range [][]*Sandbox{listed.Items, found.Items} {
		types := make(map[string]GPUType, len(items))
		for _, item := range items {
			types[item.ID()] = item.Info().GPUType
		}
		require.Equal(t, map[string]GPUType{"sbx-h100": GPUTypeH100, "sbx-spark": GPUTypeGB10, "sbx-cpu": ""}, types)
	}
}

func TestCreateGPU_sendsLinuxSizingAndNeverLinuxOnlyFields(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/gpu": jsonHandler(t, gpuCreated)})
	client := newTestClient(t, fake.Server)
	cpuMax := 8.0
	blockAll := true
	// When
	_, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{
		Resources:     &Resources{CPU: 4, CPUMax: &cpuMax, MemoryMiB: 16384, DiskMiB: 51200},
		User:          "root",
		NetworkPolicy: &NetworkPolicySpec{BlockAll: &blockAll},
	})
	// Then
	require.NoError(t, err)
	body := gpuRequestBody(t, fake)
	require.Equal(t, []any{4.0, 8.0, 16384.0, 51200.0}, []any{body["cpu"], body["cores_max"], body["memory_mib"], body["disk_mib"]})
	require.Equal(t, "root", body["user"])
	require.Equal(t, map[string]any{"block_all": true}, body["network_policy"])
	// CreateGpuSandboxRequest is closed (additionalProperties: false).
	for _, key := range []string{"persistent", "spot", "cpu_arch", "cpu_type", "desktop"} {
		require.NotContains(t, body, key)
	}
}

func TestCreateGPU_refusesInvalidInputBeforeAnyRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		image   string
		options CreateGPUOptions
		message string
	}{
		"blank image":      {" ", CreateGPUOptions{}, "image must be a non-empty string"},
		"invalid type":     {"img_abc", CreateGPUOptions{GPUType: []GPUType{"\xff"}}, "GPUType entries must be valid UTF-8"},
		"stop on timeout":  {"img_abc", CreateGPUOptions{LifecyclePolicy: &LifecyclePolicyOptions{OnTimeout: LifecycleActionStop}}, "stop requires a persistent, non-GPU sandbox"},
		"pause on timeout": {"img_abc", CreateGPUOptions{LifecyclePolicy: &LifecyclePolicyOptions{OnTimeout: LifecycleActionPause}}, "pause requires a persistent Linux sandbox"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/gpu": jsonHandler(t, gpuCreated)})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.CreateGPU(t.Context(), tc.image, &tc.options)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, tc.message)
			require.Empty(t, fake.requests())
		})
	}
}

func TestCreateGPU_gb10TakesItsClassFromTheFirstRead(t *testing.T) {
	for _, refreshFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "fork first", true: "refresh first"}[refreshFirst], func(t *testing.T) {
			// Given: no class is assumed at create, so Fork reads the source
			// first and behaves the same before and after Refresh.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/gpu":      jsonHandler(t, gpuCreated),
				"GET /sandboxes/sbx":       jsonHandler(t, sparkDetail("sbx")),
				"POST /sandboxes/sbx/fork": jsonHandler(t, map[string]any{"id": "sbx-fork", "status": "running", "forked_from": "sbx"}),
				"GET /sandboxes/sbx-fork":  jsonHandler(t, sparkDetail("sbx-fork")),
			})
			client := newTestClient(t, fake.Server)
			sandbox, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{GPUType: []GPUType{GPUTypeGB10}, Wait: NoWait})
			require.NoError(t, err)
			require.Equal(t, SandboxClass(""), sandbox.Info().Class)
			if refreshFirst {
				require.NoError(t, sandbox.Refresh(t.Context()))
				require.Equal(t, SandboxClassLinux, sandbox.Info().Class)
				require.NotNil(t, sandbox.Info().GPUCount)
				require.Equal(t, 1, *sandbox.Info().GPUCount)
				require.Equal(t, GPUTypeGB10, sandbox.Info().GPUType)
			}
			// When
			fork, err := sandbox.Fork(t.Context(), &ForkOptions{Wait: 5 * time.Second})
			// Then
			require.NoError(t, err)
			require.Equal(t, "sbx-fork", fork.ID())
			forks := 0
			for _, request := range fake.requests() {
				if request.Method == http.MethodPost && request.Path == "/sandboxes/sbx/fork" {
					forks++
				}
			}
			require.Equal(t, 1, forks)
			require.Equal(t, SandboxClassLinux, sandbox.Info().Class)
			require.Equal(t, GPUTypeGB10, sandbox.Info().GPUType)
		})
	}
}

func TestCreateGPU_whenClientIsClosed(t *testing.T) {
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	client := newTestClient(t, fake.Server)
	require.NoError(t, client.Close())
	_, err := client.CreateGPU(t.Context(), "img_abc", nil)
	require.ErrorIs(t, err, ErrClientClosed)
}

func TestGet_whenGPUCountIsOutsideInt32_isAMalformedResponse(t *testing.T) {
	for _, count := range []int64{1 << 31, -(1 << 31) - 1, 1<<32 + 1} {
		t.Run(strconv.FormatInt(count, 10), func(t *testing.T) {
			// Given
			detail := sparkDetail("sbx")
			detail["gpu_count"] = count
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.Get(t.Context(), "sbx", nil)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "gpu_count")
		})
	}
}

func TestGet_whenGPUCountIsAtTheInt32Bounds_acceptsIt(t *testing.T) {
	for _, count := range []int64{math.MaxInt32, math.MinInt32} {
		t.Run(strconv.FormatInt(count, 10), func(t *testing.T) {
			// Given
			detail := sparkDetail("sbx")
			detail["gpu_count"] = count
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
			client := newTestClient(t, fake.Server)
			// When
			sandbox, err := client.Get(t.Context(), "sbx", nil)
			// Then
			require.NoError(t, err)
			require.NotNil(t, sandbox.Info().GPUCount)
			require.Equal(t, int(count), *sandbox.Info().GPUCount)
		})
	}
}
