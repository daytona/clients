// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func proxiedPolicyFixture(proxy any) map[string]any {
	return map[string]any{
		"desired_revision": 2, "status": "pending",
		"desired": map[string]any{"version": 3, "block_all": false, "allow_cidrs": []string{}, "outbound_proxy": proxy},
	}
}

func requestField(t *testing.T, body []byte, name string) json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &object))
	return object[name]
}

func TestCreateOutboundProxy(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		call func(*Client, *NetworkPolicySpec) error
	}{
		{"linux", "/sandboxes", func(c *Client, spec *NetworkPolicySpec) error {
			_, err := c.Create(t.Context(), "base", &CreateOptions{Wait: NoWait, NetworkPolicy: spec})
			return err
		}},
		{"macos", "/sandboxes/macos", func(c *Client, spec *NetworkPolicySpec) error {
			_, err := c.CreateMacOS(t.Context(), "base", &CreateMacOSOptions{Wait: NoWait, NetworkPolicy: spec})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST " + tc.path: jsonHandler(t, map[string]any{"id": "sbx", "status": "running"}),
			})
			client := newTestClient(t, fake.Server)
			domains := []string{"pypi.org"}
			// When
			require.NoError(t, tc.call(client, &NetworkPolicySpec{
				AllowDomains:  &domains,
				OutboundProxy: &OutboundProxySpec{URL: "https://proxy.example.com:8443", CredentialsSecret: "proxy-creds"},
			}))
			require.NoError(t, tc.call(client, &NetworkPolicySpec{AllowDomains: &domains}))
			// Then
			requests := fake.requests()
			require.Len(t, requests, 2)
			require.JSONEq(t, `{"allow_domains":["pypi.org"],
				"outbound_proxy":{"url":"https://proxy.example.com:8443","credentials_secret":"proxy-creds"}}`,
				string(requestField(t, requests[0].Body, "network_policy")))
			require.NotContains(t, string(requests[1].Body), "outbound_proxy")
			require.JSONEq(t, `{"allow_domains":["pypi.org"]}`, string(requestField(t, requests[1].Body, "network_policy")))
		})
	}
}

func TestMacOSOutboundProxyTransparentTCP(t *testing.T) {
	proxy := map[string]any{"url": "https://p.example:443", "credentials_secret": "creds", "transparent_tcp": true}
	policy := map[string]any{"version": 8, "block_all": true, "allow_cidrs": []string{}, "outbound_proxy": proxy}
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/macos": jsonHandler(t, map[string]any{"id": "sbx", "status": "running"}),
		"PUT /sandboxes/sbx/network-policy": policyResponse(t, map[string]any{
			"desired_revision": 2, "desired": policy, "status": "pending",
		}),
		"GET /sandboxes/sbx/network-policy": policyResponse(t, map[string]any{
			"desired_revision": 2, "desired": policy, "applied_revision": 2, "applied": policy, "status": "applied",
		}),
	})
	client := newTestClient(t, fake.Server)
	spec := NetworkPolicySpec{OutboundProxy: &OutboundProxySpec{
		URL: "https://p.example", CredentialsSecret: "creds", TransparentTCP: true,
	}}
	const body = `{"outbound_proxy":{"url":"https://p.example","credentials_secret":"creds","transparent_tcp":true}}`
	sandbox, err := client.CreateMacOS(t.Context(), "base", &CreateMacOSOptions{Wait: NoWait, NetworkPolicy: &spec})
	require.NoError(t, err)
	require.JSONEq(t, body, string(requestField(t, fake.requests()[0].Body, "network_policy")))

	updated, err := sandbox.UpdateNetworkPolicy(t.Context(), spec, &IfMatchOptions{IfMatch: `"np-1"`})
	require.NoError(t, err)
	require.JSONEq(t, body, string(fake.requests()[1].Body))
	want := &OutboundProxy{URL: "https://p.example:443", CredentialsSecret: "creds", TransparentTCP: true}
	require.Equal(t, want, updated.Desired.OutboundProxy)

	info, err := sandbox.GetNetworkPolicy(t.Context())
	require.NoError(t, err)
	require.Equal(t, int64(8), info.Desired.Version)
	require.Equal(t, want, info.Desired.OutboundProxy)
	require.Equal(t, int64(8), info.Applied.Version)
	require.Equal(t, want, info.Applied.OutboundProxy)
}

func TestSandboxNetworkUpdateOutboundProxy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proxy OutboundProxySpec
		body  string
	}{
		{
			"credentials",
			OutboundProxySpec{URL: "https://p.example", CredentialsSecret: "creds"},
			`{"outbound_proxy":{"url":"https://p.example","credentials_secret":"creds"}}`,
		},
		{
			"upper-case scheme",
			OutboundProxySpec{URL: "HTTPS://p.example", CredentialsSecret: "creds"},
			`{"outbound_proxy":{"url":"HTTPS://p.example","credentials_secret":"creds"}}`,
		},
		{"no credentials", OutboundProxySpec{URL: "http://10.0.0.1:3128"}, `{"outbound_proxy":{"url":"http://10.0.0.1:3128"}}`},
		// An empty secret is no credentials, with an https or an http URL.
		{
			"empty secret over https",
			OutboundProxySpec{URL: "https://p.example", CredentialsSecret: ""},
			`{"outbound_proxy":{"url":"https://p.example"}}`,
		},
		{
			"empty secret over http",
			OutboundProxySpec{URL: "http://p.example", CredentialsSecret: ""},
			`{"outbound_proxy":{"url":"http://p.example"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"PUT /sandboxes/sbx/network-policy": policyResponse(t, proxiedPolicyFixture(
					map[string]any{"url": "https://p.example:443", "credentials_secret": "creds"})),
			})
			sandbox := newMutatorSandbox(t, fake)
			proxy := tc.proxy
			// When
			info, err := sandbox.UpdateNetworkPolicy(t.Context(), NetworkPolicySpec{OutboundProxy: &proxy},
				&IfMatchOptions{IfMatch: `"np-1"`})
			// Then
			require.NoError(t, err)
			require.JSONEq(t, tc.body, string(fake.requests()[0].Body))
			require.Equal(t, int64(3), info.Desired.Version)
			require.Equal(t, &OutboundProxy{URL: "https://p.example:443", CredentialsSecret: "creds"}, info.Desired.OutboundProxy)
		})
	}
}

func TestSandboxNetworkOutboundProxyNeedsHTTPSWithCredentials(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	sandbox := newMutatorSandbox(t, fake)
	// When
	_, err := sandbox.UpdateNetworkPolicy(t.Context(), NetworkPolicySpec{
		OutboundProxy: &OutboundProxySpec{URL: "http://p.example", CredentialsSecret: "creds"},
	}, &IfMatchOptions{IfMatch: `"np-1"`})
	// Then
	require.ErrorIs(t, err, ErrBadRequest)
	var sdkErr *Error
	require.ErrorAs(t, err, &sdkErr)
	require.Equal(t, "SDK", sdkErr.Source)
	require.Contains(t, sdkErr.Message, "must use https when CredentialsSecret is set")
	require.Empty(t, fake.requests())
}

func TestSandboxNetworkReadsOutboundProxy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proxy any
		want  *OutboundProxy
		error string
	}{
		{"absent", nil, nil, ""},
		{"no credentials", map[string]any{"url": "http://p.example:80"}, &OutboundProxy{URL: "http://p.example:80"}, ""},
		{"null credentials", map[string]any{"url": "http://p.example:80", "credentials_secret": nil}, &OutboundProxy{URL: "http://p.example:80"}, ""},
		{"null transparent TCP", map[string]any{"url": "http://p.example:80", "transparent_tcp": nil}, &OutboundProxy{URL: "http://p.example:80"}, ""},
		{"not an object", "http://p.example", nil, "desired.outbound_proxy"},
		{"no url", map[string]any{}, nil, "response field desired.outbound_proxy.url is required"},
		{
			"bad secret",
			map[string]any{"url": "http://p.example:80", "credentials_secret": 7},
			nil,
			"response field desired.outbound_proxy.credentials_secret has an invalid type",
		},
		{
			"non-boolean transparent TCP",
			map[string]any{"url": "https://p.example:443", "transparent_tcp": "true"},
			nil,
			"response field desired.outbound_proxy.transparent_tcp has an invalid type",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx/network-policy": policyResponse(t, proxiedPolicyFixture(tc.proxy)),
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			info, err := sandbox.GetNetworkPolicy(t.Context())
			// Then
			if tc.error != "" {
				require.ErrorIs(t, err, ErrBadRequest)
				require.Contains(t, err.Error(), tc.error)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, info.Desired.OutboundProxy)
		})
	}
}

func TestSandboxNetworkOutboundProxyUnavailableIsTheAPIError(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"PUT /sandboxes/sbx/network-policy": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			writeJSON(t, w, map[string]any{
				"code": "SERVICE_UNAVAILABLE", "message": "outbound proxy is not available", "source": "API",
			})
		},
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	_, err := sandbox.UpdateNetworkPolicy(t.Context(), NetworkPolicySpec{
		OutboundProxy: &OutboundProxySpec{URL: "http://p.example"},
	}, &IfMatchOptions{IfMatch: `"np-1"`})
	// Then
	require.ErrorIs(t, err, ErrServiceUnavailable)
	require.Contains(t, err.Error(), "outbound proxy is not available")
	require.Len(t, fake.requests(), 1)
}

func TestSandboxNetworkMacOSProxyResetCanRequireStopping(t *testing.T) {
	const message = "The sandbox is running. Stop the sandbox, then remove the proxy."
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"PUT /sandboxes/sbx/network-policy": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			writeJSON(t, w, map[string]any{
				"code": "MACOS_OUTBOUND_PROXY_REMOVAL_REQUIRES_STOP", "message": message, "source": "DAYTONA_API",
			})
		},
	})
	sandbox := newMutatorSandbox(t, fake)
	_, err := sandbox.ResetNetworkPolicy(t.Context(), &IfMatchOptions{IfMatch: `"np-1"`})
	require.ErrorIs(t, err, ErrMacosOutboundProxyRemovalRequiresStop)
	require.ErrorIs(t, err, ErrConflict)
	var detail *Error
	require.ErrorAs(t, err, &detail)
	require.Equal(t, CodeMacosOutboundProxyRemovalRequiresStop, detail.Code)
	require.Equal(t, message, detail.Message)
	require.Len(t, fake.requests(), 1)
}
