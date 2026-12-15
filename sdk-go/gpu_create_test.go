// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// GPU creation: POST /sandboxes/gpu, GPUType, and the GPUCount / GPUType
// options. Mirrors sdk-python/tests/test_gpu_create.py.

var gpuCreated = map[string]any{"id": "sbx", "status": "running", "wait_cap_seconds": 3}

// sparkDetail is a DGX Spark (GB10) sandbox as the API reports it: class
// linux, no passed-through cards.
func sparkDetail(id string) map[string]any {
	detail := sandboxFixture(id)
	detail["region_id"], detail["gpu_count"] = "spark-region", 0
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
}

func TestCreateGPU_sendsLinuxSizingAndNeverLinuxOnlyFields(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/gpu": jsonHandler(t, gpuCreated)})
	client := newTestClient(t, fake.Server)
	cpuMax := 8.0
	blockAll := true
	// When
	_, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{
		Resources:     &Resources{CPU: 4, CPUMax: &cpuMax, MemoryGiB: 16, DiskGiB: 50},
		User:          "root",
		NetworkPolicy: &NetworkPolicySpec{BlockAll: &blockAll},
	})
	// Then
	require.NoError(t, err)
	body := gpuRequestBody(t, fake)
	require.Equal(t, []any{4.0, 8.0, 16384.0, 51200.0}, []any{body["cpu"], body["cores_max"], body["memory_mib"], body["disk_mib"]})
	require.Equal(t, "root", body["user"])
	require.Equal(t, map[string]any{"block_all": true}, body["network_policy"])
	// CreateGpuSandboxRequest is closed (additionalProperties: false); spot is
	// sent only when asked for.
	for _, key := range []string{"persistent", "spot", "cpu_arch", "cpu_type", "desktop"} {
		require.NotContains(t, body, key)
	}
}

func TestCreateGPU_sendsSpotOnlyWhenTrue(t *testing.T) {
	for _, tc := range []struct {
		name string
		spot bool
	}{
		{"spot", true},
		// On-demand is the default: false leaves the field out.
		{"on-demand", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/gpu": jsonHandler(t, gpuCreated)})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{GPUType: []GPUType{GPUTypeH100}, Spot: tc.spot})
			// Then
			require.NoError(t, err)
			body := gpuRequestBody(t, fake)
			if tc.spot {
				require.Equal(t, true, body["spot"])
			} else {
				require.NotContains(t, body, "spot")
			}
			require.Equal(t, "h100", body["gpu_type"])
		})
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
				require.Equal(t, 0, *sandbox.Info().GPUCount)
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
