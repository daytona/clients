// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNetworkPolicyPassthrough_update_sendsPassthroughDomains(t *testing.T) {
	domains := []string{"pinned.example.com", "*.example.org"}
	empty := []string{}
	for _, tc := range []struct {
		name string
		spec NetworkPolicySpec
		body string
	}{
		{
			"listed",
			NetworkPolicySpec{AllowDomains: &domains, PassthroughDomains: domains},
			`{"allow_domains":["pinned.example.com","*.example.org"],"passthrough_domains":["pinned.example.com","*.example.org"]}`,
		},
		{"empty", NetworkPolicySpec{AllowDomains: &empty, PassthroughDomains: []string{}}, `{"allow_domains":[],"passthrough_domains":[]}`},
		{"nil", NetworkPolicySpec{AllowDomains: &empty}, `{"allow_domains":[]}`},
		// The membership check against AllowDomains is the API's.
		{"without allow list", NetworkPolicySpec{PassthroughDomains: []string{"a.example"}}, `{"passthrough_domains":["a.example"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"PUT /sandboxes/sbx/network-policy": policyResponse(t, networkPolicyFixture()),
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			_, err := sandbox.UpdateNetworkPolicy(t.Context(), tc.spec, &IfMatchOptions{IfMatch: `"np-6"`})
			// Then
			require.NoError(t, err)
			require.Len(t, fake.requests(), 1)
			require.JSONEq(t, tc.body, string(fake.requests()[0].Body))
		})
	}
}

func TestNetworkPolicyPassthrough_body_copiesCallerSlice(t *testing.T) {
	// Given
	domains := []string{"a.example"}
	// When
	body, err := networkPolicyBody(NetworkPolicySpec{AllowDomains: &domains, PassthroughDomains: domains})
	domains[0] = "b.example"
	// Then
	require.NoError(t, err)
	require.Equal(t, []string{"a.example"}, *body.PassthroughDomains)
}

func TestNetworkPolicyPassthrough_get_readsPassthroughDomains(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  []string
	}{
		{"listed", []string{"a.example"}, []string{"a.example"}},
		{"absent", nil, nil},
		{"empty", []string{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			body := networkPolicyFixture()
			desired, ok := body["desired"].(map[string]any)
			require.True(t, ok)
			if tc.value != nil {
				desired["passthrough_domains"] = tc.value
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx/network-policy": policyResponse(t, body),
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			info, err := sandbox.GetNetworkPolicy(t.Context())
			// Then
			require.NoError(t, err)
			require.Equal(t, tc.want, info.Desired.PassthroughDomains)
		})
	}
}

func TestNetworkPolicyPassthrough_get_rejectsMalformedList(t *testing.T) {
	for index, value := range []any{"one", []any{nil}, []any{true}} {
		t.Run(string(rune('a'+index)), func(t *testing.T) {
			// Given
			body := networkPolicyFixture()
			desired, ok := body["desired"].(map[string]any)
			require.True(t, ok)
			desired["passthrough_domains"] = value
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx/network-policy": policyResponse(t, body),
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			_, err := sandbox.GetNetworkPolicy(t.Context())
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "desired.passthrough_domains")
		})
	}
}
