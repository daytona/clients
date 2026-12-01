// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMCPEndpointMintsNarrowCredential(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts *MCPEndpointOptions
		body string
	}{
		{"nil default", nil, `{"operations":["toolbox:exec","toolbox:fs"],"ports":[]}`},
		{"zero default", &MCPEndpointOptions{}, `{"operations":["toolbox:exec","toolbox:fs"],"ports":[]}`},
		{"requested lifetime", &MCPEndpointOptions{TTL: 15 * time.Minute}, `{"operations":["toolbox:exec","toolbox:fs"],"ports":[],"ttl_seconds":900}`},
		{"one second", &MCPEndpointOptions{TTL: time.Second}, `{"operations":["toolbox:exec","toolbox:fs"],"ports":[],"ttl_seconds":1}`},
		{"one hour", &MCPEndpointOptions{TTL: time.Hour}, `{"operations":["toolbox:exec","toolbox:fs"],"ports":[],"ttl_seconds":3600}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/access-token": jsonHandler(t, sandboxAccessFixture()),
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			endpoint, err := sandbox.MCPEndpoint(t.Context(), tc.opts)
			// Then
			require.NoError(t, err)
			require.Len(t, fake.requests(), 1)
			request := fake.requests()[0]
			require.JSONEq(t, tc.body, string(request.Body))
			require.Equal(t, "Bearer test-key", request.Header.Get("Authorization"))
			require.Equal(t, http.Header{"Authorization": {"Bearer delegated-" + "credential"}}, endpoint.Headers)
			require.Equal(t, time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC), endpoint.ExpiresAt)
			require.Equal(t, 660*time.Second, endpoint.RecommendedTimeout)
			token, _ := sandbox.AccessToken()
			require.Equal(t, "caller-"+"credential", token)
		})
	}
}

func TestMCPEndpointUsesScopedToolboxURL(t *testing.T) {
	for _, tc := range []struct {
		name   string
		base   string
		direct string
		want   string
	}{
		{"plain", "/toolbox/", "", "/toolbox/sbx/mcp"},
		{"camel placeholder", "/{sandboxId}/toolbox/", "", "/sbx/toolbox/mcp"},
		{"snake placeholder", "/{sandbox_id}/toolbox/", "", "/sbx/toolbox/mcp"},
		{"direct", "", "/custom/sbx/", "/custom/sbx/mcp"},
		{"direct placeholder", "", "/custom/{sandboxId}/", "/custom/sbx/mcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/access-token": jsonHandler(t, sandboxAccessFixture()),
			})
			client := newTestClient(t, fake.Server)
			options := GetSandboxOptions{}
			if tc.direct != "" {
				options.ToolboxURL = fake.Server.URL + tc.direct
			}
			sandbox, err := client.newSandbox(sandboxInit{
				Info: SandboxInfo{ID: "sbx"}, ToolboxURL: fake.Server.URL + tc.base, Options: options,
			})
			require.NoError(t, err)
			// When
			endpoint, err := sandbox.MCPEndpoint(t.Context(), nil)
			// Then
			require.NoError(t, err)
			require.Equal(t, fake.Server.URL+tc.want, endpoint.URL)
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestMCPEndpointRejectsInvalidTTLBeforeIO(t *testing.T) {
	for name, ttl := range map[string]time.Duration{
		"negative": -time.Second, "fractional": 1500 * time.Millisecond,
		"subsecond": time.Nanosecond, "over hour": 3601 * time.Second,
		"over hour fraction": time.Hour + time.Nanosecond, "sentinel": NoTimeout,
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, nil)
			sandbox := newMutatorSandbox(t, fake)
			// When
			endpoint, err := sandbox.MCPEndpoint(t.Context(), &MCPEndpointOptions{TTL: ttl})
			// Then
			require.Nil(t, endpoint)
			require.ErrorIs(t, err, ErrBadRequest)
			var sdkErr *Error
			require.ErrorAs(t, err, &sdkErr)
			require.Equal(t, "SDK", sdkErr.Source)
			require.Equal(t, http.StatusBadRequest, sdkErr.StatusCode)
			require.Empty(t, fake.requests())
		})
	}
}

func TestMCPEndpointFormattingRedactsCredentials(t *testing.T) {
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		t.Run(format, func(t *testing.T) {
			// Given
			secret := "delegated-" + "credential"
			endpoint := MCPEndpoint{
				URL:     "https://toolbox.invalid/sbx/mcp",
				Headers: http.Header{"Authorization": {"Bearer " + secret}},
			}
			// When
			description := fmt.Sprintf(format, endpoint)
			pointerDescription := fmt.Sprintf(format, &endpoint)
			// Then
			require.NotContains(t, description, secret)
			require.NotContains(t, pointerDescription, secret)
			require.Contains(t, description, "MCPEndpoint")
		})
	}
}

func TestMCPEndpointPreservesMintFailure(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/access-token": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		},
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	endpoint, err := sandbox.MCPEndpoint(t.Context(), nil)
	// Then
	require.Nil(t, endpoint)
	require.ErrorIs(t, err, ErrForbidden)
	require.Len(t, fake.requests(), 1)
}

func TestMCPEndpointHonorsCancellation(t *testing.T) {
	// Given
	fake := newFakeServer(t, nil)
	sandbox := newMutatorSandbox(t, fake)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// When
	endpoint, err := sandbox.MCPEndpoint(ctx, nil)
	// Then
	require.Nil(t, endpoint)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, fake.requests())
}
