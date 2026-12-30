// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

const kvmSandboxID = "55555555-5555-5555-5555-555555555555"

func kvmCreateRequests(body string) []expectedRequest {
	return []expectedRequest{{
		method:   http.MethodPost,
		path:     "/sandboxes",
		status:   202,
		bodyJSON: body,
		response: `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"` + kvmSandboxID + `","name":"box","status":"pending","region_id":"us","wait_cap_seconds":3}`,
	}, {method: http.MethodGet, path: "/sandboxes/" + kvmSandboxID, status: 200, response: sandboxDetailFixture(kvmSandboxID, "linux", "pending")}}
}

func TestSandboxCreate_kvmFlagSendsKVM(t *testing.T) {
	for _, tc := range []struct {
		args []string
		body string
	}{
		{[]string{"--kvm"}, `{"kvm":true}`},
		{[]string{"--kvm=false"}, `{"kvm":false}`},
		{nil, `{}`},
	} {
		args := append([]string{"sandbox", "create", "--no-wait"}, tc.args...)
		_, _, err := runCLI(t, args, kvmCreateRequests(tc.body))
		require.NoError(t, err, "%v", tc.args)
	}
}

func TestSandboxCreate_kvmFlagOnlyOnTheLinuxImageCreate(t *testing.T) {
	for _, args := range [][]string{
		{"sandbox", "create-from-snapshot", "snap_abc123", "--kvm"},
		{"sandbox", "create-macos", "--image", "base-macos", "--kvm"},
		{"sandbox", "create-gpu", "cuda-image", "--kvm"},
	} {
		_, _, err := runCLI(t, args, nil)
		require.Error(t, err, "%v", args)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", args)
		require.ErrorContains(t, err, "unknown flag", "%v", args)
	}
}

func TestSandboxCreate_kvmHelpNamesTheRestrictions(t *testing.T) {
	help, _, err := runCLI(t, []string{"sandbox", "create", "--help"}, nil)
	require.NoError(t, err)
	text := squashSpaces(help)
	for _, line := range []string{
		"--kvm nested virtualization: the sandbox boots with /dev/kvm and can run virtual machines",
		"daytona sandbox create --kvm",
	} {
		require.Contains(t, text, line)
	}
}

func TestSandboxGet_displaysKVM_onlyForAKVMSandbox(t *testing.T) {
	for _, tc := range []struct {
		kvm  string
		want bool
	}{
		{`true`, true},
		{`false`, false},
		{``, false},
	} {
		detail := sandboxDetailFixture(kvmSandboxID, "linux", "running")
		if tc.kvm != "" {
			detail = strings.Replace(detail, `"disk_mib":1024,`, `"disk_mib":1024,"kvm":`+tc.kvm+`,`, 1)
		}
		out, _, err := runCLIWithOutput(t, "table", []string{"sandbox", "get", kvmSandboxID}, []expectedRequest{
			{method: http.MethodGet, path: "/sandboxes/" + kvmSandboxID, status: 200, response: detail},
		})
		require.NoError(t, err)
		if tc.want {
			require.Contains(t, squashSpaces(out), "kvm true")
		} else {
			require.NotContains(t, out, "kvm")
		}

		out, _, err = runCLI(t, []string{"sandbox", "get", kvmSandboxID}, []expectedRequest{
			{method: http.MethodGet, path: "/sandboxes/" + kvmSandboxID, status: 200, response: detail},
		})
		require.NoError(t, err)
		require.JSONEq(t, detail, out)
	}
}
