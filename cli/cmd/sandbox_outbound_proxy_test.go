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

const proxyCreateResponse = `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"11111111-1111-1111-1111-111111111111","name":"box","status":"pending","wait_cap_seconds":3}`

func proxyCreateRequests(bodyJSON string) []expectedRequest {
	return []expectedRequest{{
		method: http.MethodPost, path: "/sandboxes", status: 202, bodyJSON: bodyJSON, response: proxyCreateResponse,
	}, {
		method: http.MethodGet, path: "/sandboxes/11111111-1111-1111-1111-111111111111", status: 200,
		response: sandboxDetailFixture("11111111-1111-1111-1111-111111111111", "linux", "pending"),
	}}
}

func TestSandboxCreate_outboundProxyFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		body string
	}{
		{
			"proxy with credentials",
			[]string{"--outbound-proxy", "https://proxy.example.com:8443", "--outbound-proxy-credentials-secret", "proxy-creds"},
			`{"network_policy":{"outbound_proxy":{"url":"https://proxy.example.com:8443","credentials_secret":"proxy-creds"}}}`,
		},
		{
			"proxy beside an allow list",
			[]string{"--allow-domain", "pypi.org", "--outbound-proxy", "http://proxy.example.com"},
			`{"network_policy":{"allow_domains":["pypi.org"],"outbound_proxy":{"url":"http://proxy.example.com"}}}`,
		},
		{
			"no proxy flag leaves the body unchanged",
			[]string{"--allow-domain", "pypi.org"},
			`{"network_policy":{"allow_domains":["pypi.org"]}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"sandbox", "create", "--no-wait"}, tc.args...)
			_, _, err := runCLI(t, args, proxyCreateRequests(tc.body))
			require.NoError(t, err)
		})
	}
}

// Flags replace the --file body's outbound_proxy; without them the file's is sent as written.
func TestSandboxCreate_outboundProxyFlagOverridesFile(t *testing.T) {
	bodyPath := filepath.Join(t.TempDir(), "create.json")
	require.NoError(t, os.WriteFile(bodyPath, []byte(
		`{"network_policy":{"block_all":true,"outbound_proxy":{"url":"https://old.example","credentials_secret":"old"}}}`), 0o600))
	_, _, err := runCLI(t, []string{"sandbox", "create", "--file", bodyPath, "--no-wait", "--outbound-proxy", "http://new.example:3128"},
		proxyCreateRequests(`{"network_policy":{"block_all":true,"outbound_proxy":{"url":"http://new.example:3128"}}}`))
	require.NoError(t, err)
}

func TestSandboxCreate_outboundProxyUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		message string
	}{
		{"secret without proxy", []string{"--outbound-proxy-credentials-secret", "creds"}, "--outbound-proxy-credentials-secret needs --outbound-proxy"},
		{"secret over http", []string{"--outbound-proxy", "http://p.example", "--outbound-proxy-credentials-secret", "creds"}, "needs an https:// --outbound-proxy"},
		{"blank proxy", []string{"--outbound-proxy", " "}, "--outbound-proxy must not be blank"},
		{"blank secret", []string{"--outbound-proxy", "https://p.example", "--outbound-proxy-credentials-secret", ""}, "--outbound-proxy-credentials-secret must not be blank"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := runCLI(t, append([]string{"sandbox", "create", "--no-wait"}, tc.args...), nil)
			require.Error(t, err)
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.ErrorContains(t, err, tc.message)
		})
	}
}

func TestSandboxCreateMacOS_sendsOutboundProxyFlags(t *testing.T) {
	_, _, err := runCLI(t, []string{
		"sandbox", "create-macos", "--image", "base-macos", "--reservation", "region-a:res-1", "--no-wait",
		"--outbound-proxy", "https://proxy.example.com:8443", "--outbound-proxy-credentials-secret", "proxy-creds",
	}, []expectedRequest{{
		method:   http.MethodPost,
		path:     "/sandboxes/macos",
		status:   202,
		bodyJSON: `{"image":"base-macos","reservation":"region-a:res-1","network_policy":{"outbound_proxy":{"url":"https://proxy.example.com:8443","credentials_secret":"proxy-creds"}}}`,
		response: proxyCreateResponse,
	}, {
		method: http.MethodGet, path: "/sandboxes/11111111-1111-1111-1111-111111111111", status: 200,
		response: sandboxDetailFixture("11111111-1111-1111-1111-111111111111", "macos", "pending"),
	}})
	require.NoError(t, err)
}

const proxiedPolicyBody = `{"desired":{"version":3,"allow_cidrs":[],"block_all":false,"outbound_proxy":{"url":"https://proxy.example.com:443","credentials_secret":"proxy-creds"}},"applied":null,"desired_revision":2,"status":"pending"}`

func TestSandboxNetworkPolicySet_outboundProxy(t *testing.T) {
	f := newFakeAPI(t)
	f.handle(http.MethodGet, "/sandboxes/"+settingsSandboxID, sandboxDetailHandler)
	var bodies []string
	f.handle(http.MethodPut, "/sandboxes/"+settingsSandboxID+"/network-policy", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Header().Set("ETag", `"np-2"`)
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, proxiedPolicyBody)
	})
	base := []string{"--api-url", f.srv.URL, "--api-key", "k", "sandbox", "network-policy", "set", settingsSandboxID, "--if-match", `"np-1"`}

	stdout, stderr, code := runReported(t, cfgDir(t), nil, append(append([]string{}, base...), "-o", "json", "--block-all=false",
		"--outbound-proxy", "https://proxy.example.com", "--outbound-proxy-credentials-secret", "proxy-creds")...)
	require.Equal(t, 0, code, stderr)
	desired := mustJSON(t, stdout)["desired"].(map[string]any)
	assert.Equal(t, map[string]any{"url": "https://proxy.example.com:443", "credentials_secret": "proxy-creds"}, desired["outbound_proxy"])

	stdout, stderr, code = runReported(t, cfgDir(t), nil, append(append([]string{}, base...), "-o", "table", "--block-all")...)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, `"outbound_proxy":{"credentials_secret":"proxy-creds","url":"https://proxy.example.com:443"}`)

	require.Len(t, bodies, 2)
	assert.JSONEq(t, `{"block_all":false,"outbound_proxy":{"url":"https://proxy.example.com","credentials_secret":"proxy-creds"}}`, bodies[0])
	assert.JSONEq(t, `{"block_all":true}`, bodies[1])
}

func TestSandboxCreateMacos_transparentTCP(t *testing.T) {
	const body = `{"image":"base-macos","network_policy":{"outbound_proxy":{"url":"https://p.example","transparent_tcp":true}}}`
	file := filepath.Join(t.TempDir(), "create.json")
	require.NoError(t, os.WriteFile(file, []byte(body), 0o600))
	for _, args := range [][]string{
		{"--image", "base-macos", "--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp"},
		{"--file", file},
	} {
		// No --yes: the API can choose an existing reservation but cannot buy one.
		_, _, err := runCLI(t, append([]string{"sandbox", "create-macos", "--no-wait"}, args...), []expectedRequest{
			{method: http.MethodPost, path: "/sandboxes/macos", status: 202, bodyJSON: body, response: proxyCreateResponse},
			{method: http.MethodGet, path: "/sandboxes/11111111-1111-1111-1111-111111111111", status: 200,
				response: sandboxDetailFixture("11111111-1111-1111-1111-111111111111", "macos", "pending")},
		})
		require.NoError(t, err)
	}
	// Replacing the file's proxy restores the purchase confirmation, even if
	// the URL is the same.
	webProxy := []string{"sandbox", "create-macos", "--file", file, "--outbound-proxy", "https://p.example"}
	for _, args := range [][]string{nil, {"--outbound-proxy-transparent-tcp=false"}} {
		_, _, err := runCLIAllRequests(t, append(webProxy, args...), []expectedRequest{
			{method: http.MethodGet, path: "/mac-catalog", status: 200, response: macCatalogFixture()},
		})
		require.ErrorContains(t, err, "refusing to buy")
	}
	_, _, err := runCLI(t, append(webProxy, "--reservation", "new"), nil)
	require.ErrorContains(t, err, "refusing to buy")
}

func TestSandboxCreateMacos_transparentTCPUsageErrors(t *testing.T) {
	const proxy = `"outbound_proxy":{"url":"https://p.example","transparent_tcp":true}`
	const policy = `{"network_policy":{` + proxy + `}}`
	for _, tc := range []struct {
		name    string
		body    string
		args    []string
		message string
	}{
		{"file proxy not explicit", policy, []string{"--outbound-proxy-transparent-tcp"}, "needs --outbound-proxy"},
		{"false still needs proxy", `{}`, []string{"--outbound-proxy-transparent-tcp=false"}, "needs --outbound-proxy"},
		{"new reservation", policy, []string{"--reservation", "new"}, "existing reservation"},
		{"volume", policy, []string{"--volume", "data:/data"}, "--volume"},
		{"open policy", policy, []string{"--block-all=false"}, "--block-all=false"},
		{"CIDR", policy, []string{"--allow-cidr", "10.0.0.0/8"}, "cannot be combined"},
		{"passthrough", policy, []string{"--passthrough-domain", "p.example"}, "cannot be combined"},
		{"empty domain list", `{"network_policy":{"allow_domains":[]}}`, []string{"--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp"}, "--allow-domain"},
		{"malformed", `{"network_policy":{"outbound_proxy":{"url":"https://p.example","transparent_tcp":"true"}}}`, nil, "transparent_tcp"},
		{"null", `{"network_policy":{"outbound_proxy":{"url":"https://p.example","transparent_tcp":null}}}`, nil, "must be a boolean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "create.json")
			require.NoError(t, os.WriteFile(file, []byte(tc.body), 0o600))
			_, _, err := runCLI(t, append([]string{"sandbox", "create-macos", "--image", "base-macos", "--file", file}, tc.args...), nil)
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.ErrorContains(t, err, tc.message)
		})
	}

	_, _, err := runCLI(t, []string{"sandbox", "create", "--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp"}, nil)
	require.ErrorContains(t, err, "unknown flag: --outbound-proxy-transparent-tcp")
}

func TestSandboxNetworkPolicy_transparentTCP(t *testing.T) {
	const rules = `{"version":8,"block_all":true,"allow_cidrs":[],"outbound_proxy":{"url":"https://p.example:443","transparent_tcp":true}}`
	const response = `{"desired":` + rules + `,"applied":` + rules + `,"desired_revision":2,"applied_revision":2,"status":"applied"}`
	detail := expectedRequest{method: http.MethodGet, path: "/sandboxes/" + settingsSandboxID, status: 200,
		response: sandboxDetailFixture(settingsSandboxID, "macos", "running")}
	policy := expectedRequest{method: http.MethodGet, path: detail.path + "/network-policy", status: 200, response: response,
		headers: map[string]string{"ETag": `"np-2"`}}
	update := policy
	update.method = http.MethodPut
	update.status = http.StatusAccepted
	update.bodyJSON = `{"outbound_proxy":{"url":"https://p.example","transparent_tcp":true}}`
	update.check = func(t *testing.T, r *http.Request, _ []byte) {
		assert.Equal(t, `"np-1"`, r.Header.Get("If-Match"))
	}
	stdout, _, err := runCLI(t, []string{"sandbox", "network-policy", "set", settingsSandboxID, "--if-match", `"np-1"`,
		"--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp"}, []expectedRequest{detail, update})
	require.NoError(t, err)
	require.Equal(t, `"np-2"`, requireJSONStdout(t, stdout)["etag"])
	stdout, _, err = runCLI(t, []string{"sandbox", "network-policy", "get", settingsSandboxID}, []expectedRequest{detail, policy})
	require.NoError(t, err)
	out := requireJSONStdout(t, stdout)
	for _, key := range []string{"desired", "applied"} {
		proxy := out[key].(map[string]any)["outbound_proxy"]
		require.Equal(t, map[string]any{"url": "https://p.example:443", "transparent_tcp": true}, proxy)
	}

	const web = `{"version":3,"block_all":true,"allow_cidrs":[],"outbound_proxy":{"url":"https://p.example:443"}}`
	disable := expectedRequest{
		method: http.MethodPut, path: policy.path, status: http.StatusAccepted,
		bodyJSON: `{"block_all":true,"outbound_proxy":{"url":"https://p.example"}}`,
		response: `{"desired":` + web + `,"applied":` + rules + `,"desired_revision":3,"applied_revision":2,"status":"pending"}`,
		headers:  map[string]string{"ETag": `"np-3"`},
		check: func(t *testing.T, r *http.Request, _ []byte) {
			assert.Equal(t, `"np-2"`, r.Header.Get("If-Match"))
		},
	}
	stdout, _, err = runCLI(t, []string{"sandbox", "network-policy", "set", settingsSandboxID, "--if-match", `"np-2"`,
		"--outbound-proxy", "https://p.example", "--block-all"}, []expectedRequest{detail, disable})
	require.NoError(t, err)
	require.Equal(t, `"np-3"`, requireJSONStdout(t, stdout)["etag"])
}

func TestSandboxNetworkPolicySet_outboundProxyUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		message string
	}{
		{"secret without proxy", []string{"--block-all", "--outbound-proxy-credentials-secret", "creds"}, "--outbound-proxy-credentials-secret needs --outbound-proxy"},
		{"secret over http", []string{"--block-all", "--outbound-proxy", "http://p.example", "--outbound-proxy-credentials-secret", "creds"}, "needs an https:// --outbound-proxy"},
		// A proxy alone would drop the current rules and open egress.
		{"proxy without rules", []string{"--outbound-proxy", "https://p.example"}, "--outbound-proxy needs --allow-domain, --allow-cidr or --block-all"},
		{"secret alone", []string{"--outbound-proxy-credentials-secret", "creds"}, "--outbound-proxy needs --allow-domain, --allow-cidr or --block-all"},
		{"transparent without proxy", []string{"--outbound-proxy-transparent-tcp"}, "--outbound-proxy-transparent-tcp needs --outbound-proxy"},
		{"false without rules", []string{"--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp=false"}, "--outbound-proxy needs --allow-domain"},
		{"transparent open", []string{"--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp", "--block-all=false"}, "implies --block-all"},
		{"transparent domains", []string{"--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp", "--allow-domain", "a.example"}, "cannot be combined"},
		{"transparent CIDRs", []string{"--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp", "--allow-cidr", "10.0.0.0/8"}, "cannot be combined"},
		{"transparent passthrough", []string{"--outbound-proxy", "https://p.example", "--outbound-proxy-transparent-tcp", "--passthrough-domain", "a.example"}, "cannot be combined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"sandbox", "network-policy", "set", settingsSandboxID, "--if-match", `"np-1"`}, tc.args...)
			_, _, err := runCLI(t, args, nil)
			require.Error(t, err)
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.ErrorContains(t, err, tc.message)
		})
	}
}
