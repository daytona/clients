// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestAPIErrorFallbackCodeWhenStatusHasNoIdentifier(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{418, "HTTP_418"}, {599, "HTTP_599"}, {502, "BAD_GATEWAY"}} {
		t.Run(tc.code, func(t *testing.T) {
			// Given / When.
			result := errorResult(&api.APIError{Status: tc.status})
			// Then: observability receives a stable machine-readable identifier.
			require.Equal(t, tc.code, result.Meta["com.daytona/error_code"])
		})
	}
}

func TestAPIErrorReportsPermissionWhenSeparateFromMessage(t *testing.T) {
	// Given: a forbidden envelope whose message does not name the permission.
	resp := &http.Response{StatusCode: http.StatusForbidden,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(strings.NewReader(`{"code":"FORBIDDEN","message":"access refused","permission":"write:images"}`))}
	defer resp.Body.Close()
	// When.
	result := errorResult(upstreamError(resp, apiRequest{}))
	// Then.
	require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "write:images")
}

func TestAPIErrorScrubsCredentialsBeforeShorteningText(t *testing.T) {
	// Given: an error whose text is cut inside an echoed credential.
	credential := "dtn_" + strings.Repeat("0123456789abcdef", 2)
	ctx := creds.WithTokenRedaction(t.Context(), credential)
	limit := 10000 - len("INTERNAL") - 20
	message := strings.Repeat("a", limit-10) + credential
	// When.
	result := scrubbedErrorResult(&api.APIError{Status: 500, Code: "INTERNAL", Message: message},
		func(text string) string { return creds.RedactTokens(ctx, text) })
	// Then: no prefix of the credential survives the cut.
	text := result.Content[0].(*mcp.TextContent).Text
	require.NotContains(t, text, credential[:8])
}
