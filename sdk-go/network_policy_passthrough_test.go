// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNetworkPolicyPassthroughDomainsAreSent(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]any{"id": "sbx", "status": "running"}),
		"PUT /sandboxes/sbx/network-policy": policyResponse(t, map[string]any{
			"desired_revision": 2,
			"desired": map[string]any{
				"version": 5, "block_all": true, "allow_cidrs": []string{},
				"allow_domains": []string{"pypi.org", "*.example.com"}, "passthrough_domains": []string{"*.example.com"},
			},
		}),
	})
	client := newTestClient(t, fake.Server)
	domains := []string{"pypi.org", "*.example.com"}
	spec := NetworkPolicySpec{AllowDomains: &domains, PassthroughDomains: []string{"*.example.com"}}
	// When
	_, err := client.Create(t.Context(), "base", &CreateOptions{Wait: NoWait, NetworkPolicy: &spec})
	require.NoError(t, err)
	_, err = client.Create(t.Context(), "base", &CreateOptions{Wait: NoWait, NetworkPolicy: &NetworkPolicySpec{
		AllowDomains: &domains, PassthroughDomains: []string{},
	}})
	require.NoError(t, err)
	info, err := newMutatorSandbox(t, fake).UpdateNetworkPolicy(t.Context(), spec, &IfMatchOptions{IfMatch: `"np-1"`})
	// Then
	require.NoError(t, err)
	requests := fake.requests()
	require.Len(t, requests, 3)
	require.JSONEq(t, `{"allow_domains":["pypi.org","*.example.com"],"passthrough_domains":["*.example.com"]}`,
		string(requestField(t, requests[0].Body, "network_policy")))
	// Empty is the default: every allowed domain is terminated, so it is not sent.
	require.JSONEq(t, `{"allow_domains":["pypi.org","*.example.com"]}`, string(requestField(t, requests[1].Body, "network_policy")))
	require.JSONEq(t, `{"allow_domains":["pypi.org","*.example.com"],"passthrough_domains":["*.example.com"]}`, string(requests[2].Body))
	require.Equal(t, []string{"*.example.com"}, info.Desired.PassthroughDomains)
}

func TestNetworkPolicyReadsPassthroughDomains(t *testing.T) {
	// The API reports version 5 for a policy with passthrough domains and 2
	// for one without.
	for _, tc := range []struct {
		name    string
		version int
		value   any
		want    []string
		error   string
	}{
		{"absent", 2, nil, nil, ""},
		{"empty", 2, []string{}, []string{}, ""},
		{"listed", 5, []string{"*.example.com"}, []string{"*.example.com"}, ""},
		{"not a list", 5, "example.com", nil, "desired.passthrough_domains"},
		{"not strings", 5, []any{1}, nil, "desired.passthrough_domains"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			desired := map[string]any{"version": tc.version, "block_all": true, "allow_cidrs": []string{}}
			if tc.value != nil {
				desired["passthrough_domains"] = tc.value
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx/network-policy": policyResponse(t, map[string]any{"desired_revision": 2, "desired": desired}),
			})
			// When
			info, err := newMutatorSandbox(t, fake).GetNetworkPolicy(t.Context())
			// Then
			if tc.error != "" {
				require.ErrorIs(t, err, ErrBadRequest)
				require.Contains(t, err.Error(), tc.error)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, info.Desired.PassthroughDomains)
		})
	}
}
