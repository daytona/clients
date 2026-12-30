// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestSandboxCreate_sendsWakeOnRequest_whenPersistent(t *testing.T) {
	for _, tc := range []struct {
		name, command, body string
	}{
		{"image", "create", `{"persistent":true,"lifecycle_policy":{"wake_on_request":true}}`},
		{"snapshot", "create-from-snapshot", `{"snapshot":"snap_example","lifecycle_policy":{"wake_on_request":true}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			id := "11111111-1111-1111-1111-111111111111"
			args := []string{"sandbox", tc.command}
			if tc.command == "create" {
				args = append(args, "--persistent")
			} else {
				args = append(args, "snap_example")
			}
			args = append(args, "--wake-on-request", "--no-wait")
			// When
			_, _, err := runCLI(t, args, []expectedRequest{
				{method: http.MethodPost, path: map[string]string{"create": "/sandboxes", "create-from-snapshot": "/sandboxes/from-snapshot"}[tc.command],
					status: 202, bodyJSON: tc.body,
					response: `{"name":"box","id":"` + id + `","status":"pending","toolbox_proxy_url":"https://proxy.example/test-tools","region_id":"us","wait_cap_seconds":3}`},
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "pending")},
			})
			// Then
			require.NoError(t, err)
		})
	}
}

func TestSandboxCreate_rejectsWakeOnRequest_whenUnsupported(t *testing.T) {
	for _, tc := range []struct{ command, body string }{
		{"create", `{"lifecycle_policy":{"wake_on_request":true}}`},
		{"create-macos", `{"image":"mac","persistent":true,"lifecycle_policy":{"wake_on_request":true}}`},
		{"create", `{"persistent":true,"lifecycle_policy":{"wake_on_request":"true"}}`},
	} {
		t.Run(tc.command+tc.body, func(t *testing.T) {
			// Given
			path := filepath.Join(t.TempDir(), "create.json")
			require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
			// When
			_, _, err := runCLI(t, []string{"sandbox", tc.command, "--file", path, "--no-wait"}, nil)
			// Then
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.ErrorContains(t, err, "wake_on_request")
		})
	}
}

func TestSandboxUpdate_sendsWakeOnRequest_whenSupported(t *testing.T) {
	for _, value := range []string{"true", "false"} {
		t.Run(value, func(t *testing.T) {
			// Given
			id := "11111111-1111-1111-1111-111111111111"
			detail := strings.Replace(sandboxDetailFixture(id, "linux", "running"), `"spot":false`, `"spot":false,"persistent":true`, 1)
			// When
			_, _, err := runCLI(t, []string{"sandbox", "update", id, "--wake-on-request=" + value}, []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: detail},
				{method: http.MethodPatch, path: "/sandboxes/" + id + "/lifecycle-policy", status: 200,
					bodyJSON: `{"wake_on_request":` + value + `}`, response: sandboxLifecycleFixture(id, 120, "pause")},
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: detail},
			})
			// Then
			require.NoError(t, err)
		})
	}
}

func TestSandboxUpdate_refusesWakeOnRequest_beforeAnyWrite_whenUnsupported(t *testing.T) {
	for _, class := range []string{"linux", "macos", "gpu", "windows"} {
		t.Run(class, func(t *testing.T) {
			// Given (Linux is ephemeral; all other classes are persistent.)
			id := "11111111-1111-1111-1111-111111111111"
			detail := sandboxDetailFixture(id, class, "running")
			if class != "linux" {
				detail = strings.Replace(detail, `"spot":false`, `"spot":false,"persistent":true`, 1)
			}
			// When
			_, _, err := runCLI(t, []string{"sandbox", "update", id, "--wake-on-request=true", "--label", "env=dev"}, []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: detail},
			})
			// Then
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.ErrorContains(t, err, "persistent Linux")
		})
	}
}

func TestSandboxGet_displaysWakeOnRequest_whenPresent(t *testing.T) {
	for _, output := range []string{"json", "table"} {
		for _, value := range []string{"true", "false"} {
			t.Run(output+value, func(t *testing.T) {
				// Given
				id := "11111111-1111-1111-1111-111111111111"
				detail := strings.Replace(sandboxDetailFixture(id, "linux", "running"), `"wake_on_request":false`, `"wake_on_request":`+value, 1)
				// When
				out, _, err := runCLIWithOutput(t, output, []string{"sandbox", "get", id}, []expectedRequest{
					{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: detail},
				})
				// Then
				require.NoError(t, err)
				if output == "json" {
					require.JSONEq(t, detail, out)
				} else {
					require.Contains(t, out, "lifecycle_policy.wake_on_request")
					require.Contains(t, out, value)
				}
			})
		}
	}
}
