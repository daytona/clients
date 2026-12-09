// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestDelivery_whenMutatingRequestFails(t *testing.T) {
	// Given
	cases := []struct {
		name   string
		err    error
		want   bool
		method string
	}{
		{"rejected", &OutcomeError{Code: "UNAUTHORIZED", Delivery: NotDelivered}, false, http.MethodPost},
		{"unknown", &OutcomeError{Code: "BAD_GATEWAY", Delivery: DeliveryUnknown}, true, http.MethodPost},
		{"unspecified", &OutcomeError{Code: "BAD_GATEWAY"}, true, http.MethodPost},
		{"transport", io.ErrUnexpectedEOF, true, http.MethodPost},
		{"read", &OutcomeError{Code: "BAD_GATEWAY", Delivery: DeliveryUnknown}, false, http.MethodGet},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := call{env: Env{Daemon: infoDaemon{
				read: func(context.Context, DoOptions) (*http.Response, error) { return nil, tc.err },
			}}}
			// When
			resp, err := c.do(t.Context(), requestSpec{Method: tc.method, Path: "/files/upload"})
			if resp != nil {
				require.NoError(t, resp.Body.Close())
			}
			// Then
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, tc.want, c.delivered)
		})
	}
}

func TestDaemonError_whenGuestCannotSetTrustedCode(t *testing.T) {
	// Given
	resp := &http.Response{
		StatusCode: http.StatusUnprocessableEntity,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Daytona-Trace-Id": {"trace-example"}},
		Body:       io.NopCloser(strings.NewReader(`{"code":"FORBIDDEN","message":"guest says no","source":"DAYTONA_DAEMON"}`)),
	}
	defer func() { require.NoError(t, resp.Body.Close()) }()
	// When
	result := (&call{}).failure(readDaemonError(resp))
	// Then
	require.True(t, result.Tool.IsError)
	require.Empty(t, result.Code)
	require.Empty(t, result.Tool.Meta)
	text, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.Contains(t, text.Text, "FORBIDDEN")
	require.Contains(t, text.Text, "trace-example")
}

func TestForbiddenWithoutDaytonaError_pointsAtSandboxExec(t *testing.T) {
	for _, tc := range []struct {
		name, contentType, body string
		advice                  bool
	}{
		{"firewall page", "text/html", "<html><head><title>403 Forbidden</title></head></html>", true},
		{"JSON without a code", "application/json", `{"message":"no"}`, true},
		{"toolbox refusal", "application/json", `{"code":"FORBIDDEN","message":"sandbox token does not grant fs","source":"DAYTONA_PROXY"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			resp := &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"Content-Type": {tc.contentType}},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			defer func() { require.NoError(t, resp.Body.Close()) }()
			for _, exec := range []bool{true, false} {
				// When
				failure := readDaemonError(&http.Response{
					StatusCode: resp.StatusCode, Header: resp.Header, Body: io.NopCloser(strings.NewReader(tc.body)),
				})
				result := (&call{env: Env{Grant: Grant{FS: true, Exec: exec}}}).failure(failure)
				// Then: only a refusal from outside the toolbox suggests
				// sandbox_exec, and only to a caller that may run it.
				text, ok := result.Tool.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				require.True(t, strings.HasPrefix(text.Text, "FORBIDDEN: "), text.Text)
				require.Equal(t, tc.advice && exec, strings.Contains(text.Text, "sandbox_exec"), text.Text)
				require.Equal(t, tc.advice, strings.Contains(text.Text, "something in front of the sandbox"), text.Text)
			}
		})
	}
}

func TestOlderDaemon_whenOnlyFallbackRouteMatches(t *testing.T) {
	// Given
	for _, tc := range []struct {
		code, message string
		status        int
		older         bool
	}{
		{"NOT_FOUND", "route not found", 404, true},
		{"NOT_FOUND", "missing file", 404, false},
		{"FILE_NOT_FOUND", "route not found", 404, false},
		{"NOT_FOUND", "route not found", 422, false},
		{"", "route not found", 404, false},
	} {
		t.Run(tc.code+"/"+tc.message, func(t *testing.T) {
			// When
			result := (&call{env: Env{OS: OSWindows}}).failure(&daemonError{
				Status: tc.status, Code: tc.code, Message: tc.message,
			})
			// Then
			require.Equal(t, tc.older, result.Code == "OLDER_DAEMON")
		})
	}
}

func TestLimitBody_whenOneBytePastBound(t *testing.T) {
	// Given
	for _, tc := range []struct {
		body string
		want string
		err  error
	}{
		{"abcd", "abcd", nil},
		{"abcde", "abcd", ErrBodyLimit},
	} {
		t.Run(tc.body, func(t *testing.T) {
			body := LimitBody(io.NopCloser(strings.NewReader(tc.body)), 4)
			defer func() { require.NoError(t, body.Close()) }()
			// When
			data, err := io.ReadAll(body)
			// Then
			require.Equal(t, tc.want, string(data))
			require.ErrorIs(t, err, tc.err)
		})
	}
}

func TestRegister_whenAnyDefinitionHasNoImplementation(t *testing.T) {
	// Given
	definitions := append(Definitions(false), &mcp.Tool{Name: "absent_implementation"})
	// When
	err := validateHandlers(definitions)
	// Then
	require.ErrorIs(t, err, ErrMissingHandler)
}
