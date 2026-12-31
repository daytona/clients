// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

const windowsSandboxID = "55555555-5555-5555-5555-555555555555"

func TestSandboxCreateWindows_sendsImageSizesAndSharedFlags(t *testing.T) {
	detail := sandboxDetailFixture(windowsSandboxID, "windows", "pending")
	stdout, _, err := runCLI(t, []string{
		"sandbox", "create-windows", "--image", "win2025", "--name", "desk", "--label", "team=qa", "--env", "MODE=test",
		"--cpu", "2", "--memory", "8192", "--disk", "65536", "--cpu-max", "4", "--memory-max", "16384", "--disk-max", "131072",
		"--secret", "API_TOKEN", "--port", "8080", "--persistent", "--spot", "--block-all", "--allow-cidr", "203.0.113.0/24",
		"--lifecycle-timeout", "2h", "--on-lifecycle-timeout", "pause", "--idle-timeout", "30m", "--on-idle-timeout", "stop",
		"--create-ttl", "1h", "--region", "region-a", "--no-wait",
	}, []expectedRequest{{
		method: http.MethodPost,
		path:   "/sandboxes/windows",
		status: 202,
		bodyJSON: `{"image":"win2025","name":"desk","labels":{"team":"qa","name":"desk"},"env":{"MODE":"test"},` +
			`"cpu":2,"memory_mib":8192,"disk_mib":65536,"cores_max":4,"memory_max_mib":16384,"disk_max_mib":131072,` +
			`"secrets":["API_TOKEN"],"ports":[{"port":8080}],"persistent":true,"spot":true,` +
			`"network_policy":{"block_all":true,"allow_cidrs":["203.0.113.0/24"]},` +
			`"lifecycle_policy":{"timeout_seconds":7200,"on_timeout":"pause","idle_expiry_seconds":1800,"on_idle_timeout":"stop"},` +
			`"create_timeout_seconds":3600,"region_id":"region-a"}`,
		response: `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"` + windowsSandboxID + `","name":"desk","status":"pending","region_id":"us","wait_cap_seconds":3}`,
	}, {method: http.MethodGet, path: "/sandboxes/" + windowsSandboxID, status: 200, response: detail}})
	require.NoError(t, err)
	require.JSONEq(t, detail, stdout)
}

func TestSandboxCreateWindows_refusesBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "--image is required"},
		{[]string{"--image", "win2025", "--lifecycle-timeout", "2h", "--on-lifecycle-timeout", "stop"}, `"stop" is not available for an ephemeral windows sandbox`},
		{[]string{"--image", "win2025", "--volume", "data:/data"}, "unknown flag: --volume"},
		{[]string{"--image", "win2025", "--outbound-proxy", "https://proxy.example"}, "unknown flag: --outbound-proxy"},
		{[]string{"--image", "win2025", "--allow-domain", "example.com", "--passthrough-domain", "example.com"}, "unknown flag: --passthrough-domain"},
		{[]string{"--image", "win2025", "--wake-on-request"}, "unknown flag: --wake-on-request"},
		{[]string{"--image", "win2025", "--cpu-max", "1.25"}, "multiple of 0.5"},
	} {
		_, _, err := runCLI(t, append([]string{"sandbox", "create-windows", "--no-wait"}, tc.args...), nil)
		require.ErrorContains(t, err, tc.want)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	}
}

func TestSandboxCreateWindows_withoutAccessExitsForbidden(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "create-windows", "--image", "win2025", "--no-wait"}, []expectedRequest{{
		method: http.MethodPost, path: "/sandboxes/windows", status: 403, bodyJSON: `{"image":"win2025"}`,
		response: `{"code":"FEATURE_NOT_ENABLED","source":"DAYTONA_API","message":"nope"}`,
	}})
	require.ErrorContains(t, err, "nope")
	require.Equal(t, 4, cerr.ExitCode(err))
}
