// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyOutcomeClassifiedWhenBodyLimitIsMaxInt64(t *testing.T) {
	// Given.
	response := &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{
		"Content-Type": {"application/json"},
	}, Body: io.NopCloser(strings.NewReader(`{"source":"DAYTONA_PROXY","code":"FORBIDDEN","message":"refused"}`))}
	// When.
	_, err := classify(t.Context(), response, math.MaxInt64)
	// Then.
	var outcome *sandboxtools.OutcomeError
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
}

func TestDaemonRedactsCredentialsWhenProxyEchoesThem(t *testing.T) {
	for _, headerTrace := range []bool{false, true} {
		t.Run(fmt.Sprint(headerTrace), func(t *testing.T) {
			// Given: both the sandbox token and the caller's token are echoed.
			token, bearer := "sandbox-credential-fixture", "caller-credential-fixture"
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if headerTrace {
					w.Header().Set("X-Daytona-Trace-Id", token+" "+bearer)
				}
				w.WriteHeader(http.StatusForbidden)
				_, err := fmt.Fprintf(w, `{"source":"DAYTONA_PROXY","code":%q,"message":%q,"trace_id":%q}`,
					"FORBIDDEN_"+token, "refused "+token+" "+bearer, token+" "+bearer)
				assert.NoError(t, err)
			}))
			defer upstream.Close()
			daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: upstream.URL, Token: token})
			require.NoError(t, err)
			ctx := creds.WithTokenRedaction(t.Context(), bearer)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/info", nil)
			require.NoError(t, err)
			// When.
			_, err = daemon.Do(ctx, req, 1024, sandboxtools.DoOptions{})
			// Then.
			var outcome *sandboxtools.OutcomeError
			require.ErrorAs(t, err, &outcome)
			require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
			require.NotContains(t, outcome.Message+outcome.Code, token)
			require.NotContains(t, outcome.Message+outcome.Code, bearer)
			require.Contains(t, outcome.Message, "[redacted]")
		})
	}
}

func TestProxyOutcomeUsesStatusWhenMessageIsMissing(t *testing.T) {
	// Given.
	response := &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{
		"Content-Type": {"application/json"}, "X-Daytona-Trace-Id": {"request-trace"},
	}, Body: io.NopCloser(strings.NewReader(`{"source":"DAYTONA_PROXY","code":"BAD_GATEWAY"}`))}
	// When.
	_, err := classify(t.Context(), response, 1024)
	// Then.
	var outcome *sandboxtools.OutcomeError
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, "Bad Gateway (trace request-trace)", outcome.Message)
}

func TestDaemonRequiresJSONMediaTypeForProxyOutcomes(t *testing.T) {
	for _, media := range []string{"application/json", "Application/JSON; charset=utf-8", "application/jsonl", "text/plain", "", "application/json; broken"} {
		for _, source := range []string{"DAYTONA_PROXY", "DAYTONA_API"} {
			t.Run(media+"/"+source, func(t *testing.T) {
				// Given.
				code, status := "RATE_LIMITED", http.StatusTooManyRequests
				if source == "DAYTONA_PROXY" {
					code, status = "UNAUTHORIZED", http.StatusUnauthorized
				}
				body := fmt.Sprintf(`{"source":%q,"code":%q,"message":"refused"}`, source, code)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header()["Content-Type"] = []string{media}
					w.WriteHeader(status)
					fmt.Fprint(w, body)
				}))
				defer server.Close()
				daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL, Token: "sandbox"})
				require.NoError(t, err)
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/processes", nil)
				require.NoError(t, err)
				// When.
				response, err := daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})
				// Then: non-JSON envelopes cannot assert that a mutation was not delivered.
				if media == "application/json" || media == "Application/JSON; charset=utf-8" {
					var outcome *sandboxtools.OutcomeError
					require.ErrorAs(t, err, &outcome)
					require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
					return
				}
				require.NoError(t, err)
				defer response.Body.Close()
				got, err := io.ReadAll(response.Body)
				require.NoError(t, err)
				require.Equal(t, body, string(got))
				require.Equal(t, status, response.StatusCode)
			})
		}
	}
}
