// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"io"
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxCreate_passthroughDomainFlag(t *testing.T) {
	_, _, err := runCLI(t, []string{
		"sandbox", "create", "--no-wait", "--allow-domain", "pypi.org", "--allow-domain", "api.example.com",
		"--passthrough-domain", "api.example.com",
	}, proxyCreateRequests(`{"network_policy":{"allow_domains":["pypi.org","api.example.com"],"passthrough_domains":["api.example.com"]}}`))
	require.NoError(t, err)
}

func TestSandboxNetworkPolicySet_passthroughDomains(t *testing.T) {
	f := newFakeAPI(t)
	f.handle(http.MethodGet, "/sandboxes/"+settingsSandboxID, sandboxDetailHandler)
	var body string
	f.handle(http.MethodPut, "/sandboxes/"+settingsSandboxID+"/network-policy", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("ETag", `"np-2"`)
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"desired":{"version":3,"allow_cidrs":[],"block_all":true,"allow_domains":["api.example.com"],`+
			`"passthrough_domains":["api.example.com"]},"applied":null,"desired_revision":2,"status":"pending"}`)
	})
	stdout, stderr, code := runReported(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", "k", "-o", "table",
		"sandbox", "network-policy", "set", settingsSandboxID, "--if-match", `"np-1"`,
		"--allow-domain", "api.example.com", "--passthrough-domain", "api.example.com")
	require.Equal(t, 0, code, stderr)
	assert.JSONEq(t, `{"allow_domains":["api.example.com"],"passthrough_domains":["api.example.com"]}`, body)
	assert.Contains(t, stdout, `"passthrough_domains":["api.example.com"]`)
}

func TestPassthroughDomain_needsAnAllowDomain(t *testing.T) {
	for _, args := range [][]string{
		{"sandbox", "create", "--no-wait", "--block-all", "--passthrough-domain", "api.example.com"},
		{"sandbox", "create", "--no-wait", "--block-all", "--allow-cidr", "10.0.0.0/8", "--passthrough-domain", "api.example.com"},
		{"sandbox", "network-policy", "set", settingsSandboxID, "--if-match", `"np-1"`, "--block-all", "--passthrough-domain", "api.example.com"},
	} {
		_, _, err := runCLI(t, args, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", args)
		require.Equal(t, "error: "+passthroughNeedsAllowDomain+"\n", stderrOf(err), "%v", args)
	}
}
