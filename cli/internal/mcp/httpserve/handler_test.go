// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func testHandler(t *testing.T, upstream http.Handler) *Handler {
	t.Helper()
	api := httptest.NewServer(upstream)
	t.Cleanup(api.Close)
	handler, err := New(t.Context(), testConfig(api.URL))
	require.NoError(t, err)
	t.Cleanup(handler.Close)
	return handler
}

func testConfig(apiURL string) Config {
	return Config{
		Policy: PolicyConfig{Listen: "0.0.0.0:8098", PublicURL: "https://mcp.example/mcp", PublicURLExplicit: true},
		APIURL: apiURL, Version: "test", AllowPrivateDial: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
}

func keyAPI(w http.ResponseWriter, request *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if request.URL.Path != "/api-keys/current" {
		http.Error(w, "unexpected API request", http.StatusInternalServerError)
		return
	}
	fmt.Fprint(w, `{"id":"33333333-3333-4333-8333-333333333333","project_id":"11111111-1111-4111-8111-111111111111","project_permissions":["*"],"context":{"org_id":"22222222-2222-4222-8222-222222222222","project_name":"test"}}`)
}

func protocolRequest(target, method, version string) *http.Request {
	params := `{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"}}}`
	if version < "2026-07-28" {
		params = `{}`
	}
	if method == "initialize" {
		params = `{"protocolVersion":"` + version + `","capabilities":{},"clientInfo":{"name":"test","version":"1"}}`
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request.RemoteAddr = "192.0.2.10:12345"
	request.Header.Set("Authorization", "Bearer "+strings.Join([]string{"dtn", "fixture"}, "_"))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Mcp-Protocol-Version", version)
	request.Header.Set("Mcp-Method", method)
	return request
}

func rpcBody(t *testing.T, recorder *httptest.ResponseRecorder) []byte {
	t.Helper()
	body := recorder.Body.Bytes()
	if strings.HasPrefix(recorder.Header().Get("Content-Type"), "text/event-stream") {
		for _, line := range bytes.Split(body, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("data: ")) {
				return bytes.TrimPrefix(line, []byte("data: "))
			}
		}
		t.Fatal("SSE response has no data event")
	}
	return body
}

func TestConfigurationErrorsRemainMCPResponsesAcrossRevisions(t *testing.T) {
	for _, query := range []string{"?unknown=1", "?api_writes=1&sandbox=s1", "?project=another", "?api_writes=invalid", "?sandbox=", "?project=x&project=y",
		"?api=2", "?api=0&api_writes=1", "?api=0&sandbox=s1"} {
		for _, method := range []string{"initialize", "server/discover", "tools/list"} {
			t.Run(query+"/"+method, func(t *testing.T) {
				// Given.
				handler := testHandler(t, http.HandlerFunc(keyAPI))
				version := "2026-07-28"
				if method == "initialize" {
					version = "2025-11-25"
				}
				recorder := httptest.NewRecorder()
				// When.
				handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp"+query, method, version))
				// Then.
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				var reply struct {
					Error struct {
						Code int `json:"code"`
					} `json:"error"`
				}
				require.NoError(t, json.Unmarshal(rpcBody(t, recorder), &reply))
				require.Equal(t, -31001, reply.Error.Code)
			})
		}
	}
}

func TestHTTPRequiresBearerAndNeverUsesLocalSignIn(t *testing.T) {
	for _, bearer := range []string{"", "Basic value", "Bearer unknown", "Bearer dtnv_rejected", "Bearer dtn_bad.key"} {
		t.Run(bearer, func(t *testing.T) {
			// Given.
			handler := testHandler(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("unknown bearer reached API")
			}))
			request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
			request.Header.Set("Authorization", bearer)
			recorder := httptest.NewRecorder()
			// When.
			handler.ServeHTTP(recorder, request)
			// Then.
			require.Equal(t, http.StatusUnauthorized, recorder.Code)
			require.Equal(t, "Bearer", recorder.Header().Get("WWW-Authenticate"))
			require.Equal(t, "*", recorder.Header().Get("Access-Control-Allow-Origin"))
		})
	}
}

func TestHTTPServesStatelessToolDiscovery(t *testing.T) {
	for _, version := range []string{"2025-03-26", "2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			// Given.
			handler := testHandler(t, http.HandlerFunc(keyAPI))
			recorder := httptest.NewRecorder()
			// When.
			handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", version))
			// Then.
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Empty(t, recorder.Header().Get("Mcp-Session-Id"))
			var reply struct {
				Result struct {
					Tools []struct {
						Name string `json:"name"`
					} `json:"tools"`
				} `json:"result"`
			}
			require.NoError(t, json.Unmarshal(rpcBody(t, recorder), &reply))
			require.Len(t, reply.Result.Tools, 16)
		})
	}
}

func TestHTTPLeavesOutTheAPIToolsWithAPI0(t *testing.T) {
	// Given.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp?api=0", "tools/list", "2026-07-28"))
	// Then: the default's 16 tools without daytona_api_search and daytona_api_read.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var reply struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(rpcBody(t, recorder), &reply))
	require.Len(t, reply.Result.Tools, 14)
	for _, tool := range reply.Result.Tools {
		require.False(t, strings.HasPrefix(tool.Name, "daytona_api_"), tool.Name)
	}
}

func TestHTTPResourceMetadataAliasesAndHealth(t *testing.T) {
	// Given.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	// When / Then: each path is independently addressable without a bearer.
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource", "/healthz", "/readyz"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://mcp.example"+path, nil))
		require.Equal(t, http.StatusOK, recorder.Code, path)
		if strings.HasPrefix(path, "/.well-known/") {
			var document protectedResource
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))
			require.Equal(t, "https://mcp.example/mcp", document.Resource)
			require.Equal(t, []string{"header"}, document.BearerMethods)
		}
	}
}

func TestHTTPServesTheOpenAIAppsChallengeExactly(t *testing.T) {
	for _, token := range []string{"oai_challenge-0123.ABC~", strings.Repeat("a", maxAppsChallenge)} {
		t.Run(fmt.Sprint(len(token)), func(t *testing.T) {
			// Given.
			api := httptest.NewServer(http.HandlerFunc(keyAPI))
			t.Cleanup(api.Close)
			config := testConfig(api.URL)
			config.OpenAIAppsChallenge = token
			handler, err := New(t.Context(), config)
			require.NoError(t, err)
			t.Cleanup(handler.Close)
			recorder := httptest.NewRecorder()
			// When: requested without a bearer, as the verifier does.
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://mcp.example/.well-known/openai-apps-challenge", nil))
			// Then: the token alone, without a trailing newline.
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, token, recorder.Body.String())
			require.Equal(t, "text/plain; charset=utf-8", recorder.Header().Get("Content-Type"))
			require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
		})
	}
}

func TestHTTPOpenAIAppsChallengeIsAbsentWhenUnset(t *testing.T) {
	// Given.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://mcp.example/.well-known/openai-apps-challenge", nil))
	// Then.
	require.Equal(t, http.StatusNotFound, recorder.Code)
}

func TestHTTPOpenAIAppsChallengeKeepsTheHostPolicy(t *testing.T) {
	// Given.
	api := httptest.NewServer(http.HandlerFunc(keyAPI))
	t.Cleanup(api.Close)
	config := testConfig(api.URL)
	config.OpenAIAppsChallenge = "token"
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(handler.Close)
	recorder := httptest.NewRecorder()
	// When: the request names a host the policy does not serve.
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://elsewhere.example/.well-known/openai-apps-challenge", nil))
	// Then.
	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.NotContains(t, recorder.Body.String(), "token")
}

func TestNewRefusesAMalformedOpenAIAppsChallenge(t *testing.T) {
	for _, token := range []string{"two words", "line\nbreak", "tab\tseparated", "caf\u00e9", strings.Repeat("a", maxAppsChallenge+1)} {
		t.Run(fmt.Sprintf("%q", token[:min(len(token), 16)]), func(t *testing.T) {
			// Given.
			api := httptest.NewServer(http.HandlerFunc(keyAPI))
			t.Cleanup(api.Close)
			config := testConfig(api.URL)
			config.OpenAIAppsChallenge = token
			// When.
			_, err := New(t.Context(), config)
			// Then: refused at startup, naming the setting and not the value.
			require.ErrorIs(t, err, ErrConfiguration)
			require.ErrorContains(t, err, "DAYTONA_MCP_OPENAI_APPS_CHALLENGE")
			require.NotContains(t, err.Error(), token)
		})
	}
}

func TestMetricsAreAbsentFromPublicListener(t *testing.T) {
	// Given.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://mcp.example/metrics", nil))
	// Then.
	require.Equal(t, http.StatusNotFound, recorder.Code)
}
