// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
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

func TestPassthroughDomain_mustBeAnAllowedDomain(t *testing.T) {
	for _, args := range [][]string{
		{"sandbox", "create", "--no-wait", "--allow-domain", "pypi.org", "--passthrough-domain", "api.example.com"},
		// A wildcard covers subdomains in both lists alike: a host is no match for it.
		{"sandbox", "create", "--no-wait", "--allow-domain", "*.example.com", "--passthrough-domain", "api.example.com"},
		{"sandbox", "network-policy", "set", settingsSandboxID, "--if-match", `"np-1"`, "--allow-domain", "pypi.org", "--passthrough-domain", "api.example.com"},
	} {
		_, _, err := runCLI(t, args, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", args)
		require.Contains(t, stderrOf(err), "is not an --allow-domain entry", "%v", args)
	}
	// Compared as the API normalizes both lists: case and one trailing dot.
	_, _, err := runCLI(t, []string{
		"sandbox", "create", "--no-wait", "--allow-domain", "API.example.com.", "--allow-domain", "*.Example.org", "--passthrough-domain", "api.EXAMPLE.com", "--passthrough-domain", "*.example.org.",
	}, proxyCreateRequests(`{"network_policy":{"allow_domains":["API.example.com.","*.Example.org"],"passthrough_domains":["api.EXAMPLE.com","*.example.org."]}}`))
	require.NoError(t, err)
}

// A --file body's passthrough_domains is checked against the merged allow list too.
func TestPassthroughDomain_fileBodyIsChecked(t *testing.T) {
	dir := t.TempDir()
	for body, message := range map[string]string{
		`{"network_policy":{"allow_domains":["pypi.org"],"passthrough_domains":["api.example.com"]}}`: "is not an --allow-domain entry",
		`{"network_policy":{"allow_domains":null,"passthrough_domains":["api.example.com"]}}`:         passthroughNeedsAllowDomain,
		`{"network_policy":{"block_all":true,"passthrough_domains":["api.example.com"]}}`:             passthroughNeedsAllowDomain,
		// A non-string item is refused, never dropped past the check.
		`{"network_policy":{"allow_domains":["pypi.org"],"passthrough_domains":[null]}}`:         "network_policy.passthrough_domains[0] must be a string",
		`{"network_policy":{"block_all":true,"passthrough_domains":[null]}}`:                     "network_policy.passthrough_domains[0] must be a string",
		`{"network_policy":{"allow_domains":["pypi.org",7],"passthrough_domains":["pypi.org"]}}`: "network_policy.allow_domains[1] must be a string",
	} {
		path := filepath.Join(dir, "create.json")
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		_, _, err := runCLI(t, []string{"sandbox", "create", "--file", path, "--no-wait"}, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), body)
		require.Contains(t, stderrOf(err), message, body)
	}
	// The flag's allow list over the file's passthrough entry.
	path := filepath.Join(dir, "create.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"network_policy":{"passthrough_domains":["api.example.com"]}}`), 0o600))
	_, _, err := runCLI(t, []string{"sandbox", "create", "--file", path, "--no-wait", "--allow-domain", "api.example.com"},
		proxyCreateRequests(`{"network_policy":{"allow_domains":["api.example.com"],"passthrough_domains":["api.example.com"]}}`))
	require.NoError(t, err)
}
