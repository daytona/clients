// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func sshGatewayDetail(extra map[string]any) map[string]any {
	detail := sandboxFixture("sbx")
	maps.Copy(detail, extra)
	return detail
}

func TestSandboxInfo_readExposesSSHGatewayOutsideTheJSON(t *testing.T) {
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, sshGatewayDetail(map[string]any{
		"ssh_gateway_host": "ssh.example", "ssh_gateway_port": 2222,
	}))})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.Get(t.Context(), "sbx", nil)
	require.NoError(t, err)

	info := sandbox.Info()
	require.Equal(t, "ssh.example", info.SSHGatewayHost)
	require.Equal(t, 2222, info.SSHGatewayPort)
	encoded, err := json.Marshal(sandbox.ToJSON())
	require.NoError(t, err)
	require.NotContains(t, strings.ToLower(string(encoded)), "ssh")
	require.Len(t, fake.requests(), 1)
}

func TestSandboxInfo_absentNullBlankOrZeroSSHGatewayIsEmpty(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"absent":             {},
		"null":               {"ssh_gateway_host": nil, "ssh_gateway_port": nil},
		"empty host":         {"ssh_gateway_host": "", "ssh_gateway_port": nil},
		"space host, port 0": {"ssh_gateway_host": " ", "ssh_gateway_port": 0},
		"tab host":           {"ssh_gateway_host": "\t", "ssh_gateway_port": nil},
		"separator host":     {"ssh_gateway_host": "\x1c", "ssh_gateway_port": nil},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, sshGatewayDetail(extra))})
			sandbox, err := newTestClient(t, fake.Server).Get(t.Context(), "sbx", nil)
			require.NoError(t, err)
			require.Empty(t, sandbox.Info().SSHGatewayHost)
			require.Zero(t, sandbox.Info().SSHGatewayPort)
		})
	}
}

func TestSandboxInfo_createHandleHasNoSSHGatewayUntilRefresh(t *testing.T) {
	var reads atomic.Int32
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]any{"id": "sbx", "name": "n", "status": "pending", "toolbox_proxy_url": "http://toolbox.invalid", "wait_cap_seconds": 0}),
		"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			writeJSON(t, w, sshGatewayDetail(map[string]any{"ssh_gateway_host": "ssh.example", "ssh_gateway_port": 2222}))
		},
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.Create(t.Context(), "", &CreateOptions{Wait: NoWait})
	require.NoError(t, err)
	require.Empty(t, sandbox.Info().SSHGatewayHost)
	require.Zero(t, reads.Load(), "the create reads nothing more for the gateway")

	require.NoError(t, sandbox.Refresh(t.Context()))
	require.Equal(t, "ssh.example", sandbox.Info().SSHGatewayHost)
	require.Equal(t, 2222, sandbox.Info().SSHGatewayPort)
}

func TestSandboxInfo_listAndSearchItemsCarrySSHGateway(t *testing.T) {
	item := sshGatewayDetail(map[string]any{"ssh_gateway_host": "ssh.example", "ssh_gateway_port": 2222})
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/search": jsonHandler(t, map[string]any{
		"sandboxes": []any{item}, "total": 1, "total_relation": "eq", "next_cursor": nil,
	})})
	client := newTestClient(t, fake.Server)
	listed, err := client.List(t.Context(), nil)
	require.NoError(t, err)
	found, err := client.Search(t.Context(), nil)
	require.NoError(t, err)
	for _, sandbox := range []*Sandbox{listed.Items[0], found.Items[0]} {
		require.Equal(t, "ssh.example", sandbox.Info().SSHGatewayHost)
		require.Equal(t, 2222, sandbox.Info().SSHGatewayPort)
	}
	require.Len(t, fake.requests(), 2, "one request per page, no detail reads")
}

func TestSandboxInfo_plainListFallbackItemsCarrySSHGateway(t *testing.T) {
	item := sshGatewayDetail(map[string]any{"ssh_gateway_host": "ssh.example", "ssh_gateway_port": 2222})
	var lists atomic.Int32
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/search": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotImplemented)
			writeJSON(t, w, map[string]string{"code": CodeSearchNotConfigured})
		},
		"GET /sandboxes": func(w http.ResponseWriter, _ *http.Request) {
			lists.Add(1)
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}, "next_cursor": nil})
		},
	})
	listed, err := newTestClient(t, fake.Server).List(t.Context(), nil)
	require.NoError(t, err)
	require.EqualValues(t, 1, lists.Load(), "the list came from the plain /sandboxes fallback")
	require.Equal(t, "ssh.example", listed.Items[0].Info().SSHGatewayHost)
	require.Equal(t, 2222, listed.Items[0].Info().SSHGatewayPort)
}

func TestSandboxInfo_malformedSSHGatewayIsRefused(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"negative port":    {"ssh_gateway_port": -1},
		"port above int32": {"ssh_gateway_port": int64(math.MaxInt32) + 1},
		"string port":      {"ssh_gateway_port": "2222"},
		"fractional port":  {"ssh_gateway_port": 22.5},
		"numeric host":     {"ssh_gateway_host": 7},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, sshGatewayDetail(extra))})
			_, err := newTestClient(t, fake.Server).Get(t.Context(), "sbx", nil)
			require.ErrorIs(t, err, ErrBadRequest)
			var apiErr *Error
			require.ErrorAs(t, err, &apiErr)
			require.Contains(t, apiErr.Message, "ssh_gateway_")
		})
	}
}
