// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const gpuSandboxID = "44444444-4444-4444-4444-444444444444"

func gpuCreated() string {
	return `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"` + gpuSandboxID + `","name":"trainer","status":"pending","wait_cap_seconds":3,"access_token":"gpu-create-secret"}`
}

func gpuDetail(class, gpuCount string) string {
	detail := sandboxDetailFixture(gpuSandboxID, class, "pending")
	if gpuCount != "" {
		detail = strings.Replace(detail, `"disk_mib":1024,`, `"disk_mib":1024,"gpu_count":`+gpuCount+`,`, 1)
	}
	return detail
}

func gpuCreateRequests(body string) []expectedRequest {
	return []expectedRequest{{
		method:   http.MethodPost,
		path:     "/sandboxes/gpu",
		status:   202,
		bodyJSON: body,
		response: gpuCreated(),
	}, {method: http.MethodGet, path: "/sandboxes/" + gpuSandboxID, status: 200, response: gpuDetail("gpu", "2")}}
}

// The image is the positional argument, the types are sent in the order
// given, and the create takes the Linux create's shared flags.
func TestSandboxCreateGpu_sendsImageTypesCountAndSharedFlags(t *testing.T) {
	stdout, stderr, err := runCLI(t, []string{
		"sandbox", "create-gpu", "cuda-image", "--gpu-type", "h100", "--gpu-count", "2",
		"--name", "trainer", "--label", "team=ml", "--env", "MODE=train", "--user", "ml",
		"--cpu", "16", "--memory", "262144", "--disk", "524288", "--cpu-max", "16", "--memory-max", "262144", "--disk-max", "1048576",
		"--secret", "HF_TOKEN", "--port", "8888", "--volume", "datasets:/data:ro", "--block-all", "--allow-domain", "example.com",
		"--lifecycle-timeout", "2h", "--on-lifecycle-timeout", "delete", "--idle-timeout", "30m", "--on-idle-timeout", "delete",
		"--create-ttl", "1h", "--region", "region-a", "--no-wait",
	}, []expectedRequest{{
		method: http.MethodPost,
		path:   "/sandboxes/gpu",
		status: 202,
		bodyJSON: `{"image":"cuda-image","gpu_type":"h100","gpu":2,"name":"trainer","labels":{"team":"ml","name":"trainer"},"env":{"MODE":"train"},"user":"ml",` +
			`"cpu":16,"memory_mib":262144,"disk_mib":524288,"cores_max":16,"memory_max_mib":262144,"disk_max_mib":1048576,` +
			`"secrets":["HF_TOKEN"],"ports":[{"port":8888}],"volumes":[{"volume":"datasets","mount_path":"/data","read_only":true}],` +
			`"network_policy":{"block_all":true,"allow_domains":["example.com"]},` +
			`"lifecycle_policy":{"timeout_seconds":7200,"on_timeout":"delete","idle_expiry_seconds":1800,"on_idle_timeout":"delete"},` +
			`"create_timeout_seconds":3600,"region_id":"region-a"}`,
		check: func(t *testing.T, r *http.Request, _ []byte) {
			assert.Equal(t, "name:trainer", r.Header.Get("Idempotency-Key"))
			assert.Equal(t, "region-a", r.Header.Get("x-daytona-region"))
		},
		response: gpuCreated(),
	}, {method: http.MethodGet, path: "/sandboxes/" + gpuSandboxID, status: 200, response: gpuDetail("gpu", "2")}})
	require.NoError(t, err)
	require.JSONEq(t, gpuDetail("gpu", "2"), stdout)
	require.NotContains(t, stdout, "gpu-create-secret")
	require.NotContains(t, stderr, "gpu-create-secret")
}

// Without --gpu-type no type is sent (the platform's default), and the count
// defaults to 1.
func TestSandboxCreateGpu_defaultsToOneGpuOfTheDefaultType(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "create-gpu", "cuda-image", "--no-wait"}, gpuCreateRequests(`{"image":"cuda-image","gpu":1}`))
	require.NoError(t, err)
}

// --gpu-type is repeatable and takes comma lists: several types are sent as a
// list in the order given. Any name is sent as given; the API validates it.
func TestSandboxCreateGpu_typePreferenceListKeepsOrderAndAnyName(t *testing.T) {
	for _, tc := range []struct {
		args []string
		body string
	}{
		{[]string{"--gpu-type", "h100,a100", "--gpu-type", "b200"}, `{"image":"cuda","gpu":1,"gpu_type":["h100","a100","b200"]}`},
		{[]string{"--gpu-type", "gb10"}, `{"image":"cuda","gpu":1,"gpu_type":"gb10"}`},
		{[]string{"--gpu-type", "future-gpu"}, `{"image":"cuda","gpu":1,"gpu_type":"future-gpu"}`},
		{[]string{"--gpu-count", "8"}, `{"image":"cuda","gpu":8}`},
	} {
		args := append([]string{"sandbox", "create-gpu", "cuda", "--no-wait"}, tc.args...)
		_, _, err := runCLI(t, args, gpuCreateRequests(tc.body))
		require.NoError(t, err, "%v", tc.args)
	}
}

func TestSandboxCreateGpu_refusesBlankTypesAndAMissingImage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"sandbox", "create-gpu", "cuda", "--gpu-type", ""}, "--gpu-type must not be blank"},
		{[]string{"sandbox", "create-gpu", "cuda", "--gpu-type", "h100,"}, "--gpu-type must not name a blank type"},
		{[]string{"sandbox", "create-gpu", "cuda", "--gpu-type", "h100", "--gpu-type", " "}, "--gpu-type must not name a blank type"},
		{[]string{"sandbox", "create-gpu"}, "expected exactly one <image> argument, got 0"},
		{[]string{"sandbox", "create-gpu", "a", "b"}, "expected exactly one <image> argument, got 2"},
		{[]string{"sandbox", "create-gpu", " "}, "argument <image> is empty"},
		{[]string{"sandbox", "create-gpu", "cuda", "--server-wait", "10s"}, "--server-wait has no effect with --no-wait"},
	} {
		_, _, err := runCLI(t, append(tc.args, "--no-wait"), nil)
		require.Error(t, err, "%v", tc.args)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", tc.args)
		require.ErrorContains(t, err, tc.want, "%v", tc.args)
	}
}

// A --file body is merged under the flags: the positional image wins, a
// file count is kept unless --gpu-count is given, and a null gpu_type is the
// platform's default type.
func TestSandboxCreateGpu_fileBody(t *testing.T) {
	path := filepath.Join(t.TempDir(), "create.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"image":"from-file","gpu":4,"gpu_type":null,"memory_mib":2048}`), 0o600))
	_, _, err := runCLI(t, []string{"sandbox", "create-gpu", "cuda", "--file", path, "--no-wait"},
		gpuCreateRequests(`{"image":"cuda","gpu":4,"memory_mib":2048}`))
	require.NoError(t, err)

	_, _, err = runCLI(t, []string{"sandbox", "create-gpu", "cuda", "--file", path, "--gpu-count", "2", "--gpu-type", "h100", "--no-wait"},
		gpuCreateRequests(`{"image":"cuda","gpu":2,"gpu_type":"h100","memory_mib":2048}`))
	require.NoError(t, err)

	// --gpu-count replaces a null count in the file.
	require.NoError(t, os.WriteFile(path, []byte(`{"gpu":null}`), 0o600))
	_, _, err = runCLI(t, []string{"sandbox", "create-gpu", "cuda", "--file", path, "--gpu-count", "2", "--no-wait"},
		gpuCreateRequests(`{"image":"cuda","gpu":2}`))
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte(`{"gpu_type":["h100","a100"]}`), 0o600))
	_, _, err = runCLI(t, []string{"sandbox", "create-gpu", "cuda", "--file", path, "--no-wait"},
		gpuCreateRequests(`{"image":"cuda","gpu":1,"gpu_type":["h100","a100"]}`))
	require.NoError(t, err)

	for _, tc := range []struct{ body, want string }{
		{`{"persistent":true}`, `unknown field "persistent"`},
		{`{"spot":true}`, `unknown field "spot"`},
		{`{"cpu_arch":"arm64"}`, `unknown field "cpu_arch"`},
		{`{"gpu_type":7}`, `"gpu_type" must be a string or an array of strings, not an integer`},
		{`{"gpu_type":["h100",""]}`, `"gpu_type.1" must not be blank`},
		{`{"gpu":null}`, `"gpu" must be an integer, not null`},
		{`{"lifecycle_policy":{"wake_on_request":true}}`, "--wake-on-request (wake_on_request) requires a persistent Linux sandbox"},
	} {
		require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
		_, _, err := runCLI(t, []string{"sandbox", "create-gpu", "cuda", "--file", path, "--no-wait"}, nil)
		require.Error(t, err, tc.body)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), tc.body)
		require.ErrorContains(t, err, tc.want, tc.body)
	}
}

// A GPU sandbox is never persistent: delete is its only lifecycle action.
func TestSandboxCreateGpu_refusesStopAndPauseLifecycleActions(t *testing.T) {
	for _, args := range [][]string{
		{"--lifecycle-timeout", "1h", "--on-lifecycle-timeout", "stop"},
		{"--idle-timeout", "1h", "--on-idle-timeout", "pause"},
	} {
		_, _, err := runCLI(t, append([]string{"sandbox", "create-gpu", "cuda", "--no-wait"}, args...), nil)
		require.Error(t, err, "%v", args)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", args)
		require.ErrorContains(t, err, "is not available for a gpu sandbox (allowed: delete)", "%v", args)
	}
}

// The GPU create registers only the flags its request type has.
func TestSandboxCreateGpu_refusesFlagsOfOtherSurfaces(t *testing.T) {
	for _, flag := range [][]string{
		{"--image", "cuda"},
		{"--persistent"},
		{"--spot"},
		{"--cpu-arch", "arm64"},
		{"--cpu-type", "epyc"},
		{"--wake-on-request"},
		{"--cores", "4"},
		{"--reservation", "new"},
	} {
		args := append([]string{"sandbox", "create-gpu", "cuda", "--no-wait"}, flag...)
		_, _, err := runCLI(t, args, nil)
		require.Error(t, err, "%v", flag)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", flag)
		require.ErrorContains(t, err, "unknown flag", "%v", flag)
	}
}

func TestSandboxCreateGpu_helpIsPublicAndComplete(t *testing.T) {
	parent, _, err := runCLI(t, []string{"sandbox", "--help"}, nil)
	require.NoError(t, err)
	require.Contains(t, parent, "create-gpu")

	help, _, err := runCLI(t, []string{"sandbox", "create-gpu", "--help"}, nil)
	require.NoError(t, err)
	text := squashSpaces(help)
	for _, line := range []string{
		"daytona sandbox create-gpu <image> [flags]",
		"--gpu-type TYPE GPU type, or several in order of preference (repeatable or comma-separated): gb10 (a whole NVIDIA DGX Spark), h100, or any other type name (default: the platform's default type)",
		"--gpu-count N number of GPUs, each a whole card no other sandbox uses (gb10 takes 1) (default 1)",
		"--on-lifecycle-timeout ACTION action when --lifecycle-timeout elapses: delete (a GPU sandbox is never persistent)",
		"--on-idle-timeout ACTION action when --idle-timeout elapses: delete (a GPU sandbox is never persistent)",
		"GPU sandboxes must be enabled for the organization (otherwise the API answers 403 FEATURE_NOT_ENABLED, exit 4).",
		"The sandbox detail shows the class the platform reports (gpu, or linux for a DGX Spark sandbox), gpu_count and gpu_type (the type the sandbox was placed on, such as h100 or gb10).",
		"daytona sandbox create-gpu cuda-image --gpu-type h100 --gpu-count 2",
		"daytona sandbox create-gpu cuda-image --gpu-type gb10",
		"--block-all network policy: deny all egress not explicitly allowed",
	} {
		require.Contains(t, text, line)
	}
	require.NotContains(t, help, "(default [])")
	for _, flag := range []string{"--persistent", "--spot", "--cpu-arch", "--wake-on-request", "--image "} {
		require.NotContains(t, help, flag)
	}
}

// The sandbox detail shows the GPU count when the API reports it, 0
// included, and nothing when it does not.
func TestSandboxGet_displaysGpuCount_whenReported(t *testing.T) {
	for _, tc := range []struct {
		class, count string
		want         string
	}{
		{"gpu", "2", "gpu_count 2"},
		{"linux", "1", "gpu_count 1"},
		{"linux", "0", "gpu_count 0"},
		{"linux", "", ""},
	} {
		detail := gpuDetail(tc.class, tc.count)
		out, _, err := runCLIWithOutput(t, "table", []string{"sandbox", "get", gpuSandboxID}, []expectedRequest{
			{method: http.MethodGet, path: "/sandboxes/" + gpuSandboxID, status: 200, response: detail},
		})
		require.NoError(t, err)
		text := squashSpaces(out)
		require.Contains(t, text, "class "+tc.class)
		if tc.want == "" {
			require.NotContains(t, out, "gpu_count")
		} else {
			require.Contains(t, text, tc.want)
		}

		out, _, err = runCLI(t, []string{"sandbox", "get", gpuSandboxID}, []expectedRequest{
			{method: http.MethodGet, path: "/sandboxes/" + gpuSandboxID, status: 200, response: detail},
		})
		require.NoError(t, err)
		require.JSONEq(t, detail, out)
	}
}

// The sandbox detail shows the GPU type when the API reports one, a type the
// CLI does not list included, and nothing when it does not.
func TestSandboxGet_displaysGpuType_whenReported(t *testing.T) {
	for _, tc := range []struct {
		class, gpuType string
		want           string
	}{
		{"gpu", `"h100"`, "gpu_type h100"},
		{"linux", `"gb10"`, "gpu_type gb10"},
		{"gpu", `"future-gpu"`, "gpu_type future-gpu"},
		{"gpu", `""`, ""},
		{"linux", "", ""},
	} {
		detail := gpuDetail(tc.class, "1")
		if tc.gpuType != "" {
			detail = strings.Replace(detail, `"gpu_count":1,`, `"gpu_count":1,"gpu_type":`+tc.gpuType+`,`, 1)
		}
		out, _, err := runCLIWithOutput(t, "table", []string{"sandbox", "get", gpuSandboxID}, []expectedRequest{
			{method: http.MethodGet, path: "/sandboxes/" + gpuSandboxID, status: 200, response: detail},
		})
		require.NoError(t, err)
		text := squashSpaces(out)
		require.Contains(t, text, "gpu_count 1")
		if tc.want == "" {
			require.NotContains(t, out, "gpu_type", tc.gpuType)
		} else {
			require.Contains(t, text, tc.want)
		}

		out, _, err = runCLI(t, []string{"sandbox", "get", gpuSandboxID}, []expectedRequest{
			{method: http.MethodGet, path: "/sandboxes/" + gpuSandboxID, status: 200, response: detail},
		})
		require.NoError(t, err)
		require.JSONEq(t, detail, out)
	}
}

// Completion offers the contract's GPU types.
func TestGpuTypes_areTheContractValues(t *testing.T) {
	for _, name := range gpuTypes {
		require.True(t, gen.GpuType(name).Valid(), name)
	}
	require.ElementsMatch(t, []string{"gb10", "h100"}, gpuTypes)
}

// A GPU sandbox cannot be forked: refused before the fork request, by name.
func TestSandboxFork_refusesAGpuSandbox(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "fork", gpuSandboxID, "--no-wait"}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + gpuSandboxID, status: 200, response: gpuDetail("gpu", "1")},
	})
	require.Error(t, err)
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.ErrorContains(t, err, "a GPU sandbox cannot be forked")
}
