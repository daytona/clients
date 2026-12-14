// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeSandboxCreatesSendFreshIdempotencyKeyPerCall(t *testing.T) {
	for _, tc := range []struct {
		operation string
		path      map[string]string
		body      string
		reply     string
	}{
		{"create_sandbox", nil, `{"region_id":"us"}`, runtimeCreated},
		{"create_sandbox_from_snapshot", nil, `{"snapshot":"after-setup"}`, runtimeCreated},
		{"create_macos_sandbox", nil, `{"image":"base-macos","reservation":"res_fixture"}`, runtimeCreated},
		{"create_gpu_sandbox", nil, `{"image":"cuda","gpu":1}`, runtimeCreated},
		{"fork_sandbox", map[string]string{"sandbox_id": "sbx_source"}, `{}`,
			`{"id":"sbx_fork","forked_from":"sbx_source","status":"pending","toolbox_proxy_url":"https://tools.example.test"}`},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 202, body: tc.reply}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), regional: upstream.client(), kind: "api_key", writes: true})
			arguments := map[string]any{"operation": tc.operation, "body": json.RawMessage(tc.body)}
			if tc.path != nil {
				arguments["path_params"] = tc.path
			}
			// When: two independent calls.
			for range 2 {
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write", Arguments: arguments})
				require.False(t, result.IsError, "%v", result.Content)
			}
			// Then
			requests := upstream.requests()
			require.Len(t, requests, 2)
			first := requests[0].request.Header.Get("Idempotency-Key")
			second := requests[1].request.Header.Get("Idempotency-Key")
			_, err := uuid.Parse(first)
			require.NoError(t, err, "key %q", first)
			_, err = uuid.Parse(second)
			require.NoError(t, err, "key %q", second)
			require.NotEqual(t, first, second)
		})
	}
}

func TestRuntimeCreateNullBodyIdempotencyKeyGetsHeader(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When: null is no key to the platform.
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": json.RawMessage(`{"idempotency_key":null}`)}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	_, err := uuid.Parse(requests[0].request.Header.Get("Idempotency-Key"))
	require.NoError(t, err)
}

func TestCreateHintReplacesGenericWriteAdvice(t *testing.T) {
	hint := `the sandbox may have been created: repeat the call with the same request and body idempotency_key "fixture-key" to get it instead of a second one`
	for _, tc := range []struct {
		name, want string
		cause      error
	}{
		{"connection", "CONNECTION_ERROR: API request failed; check connectivity; " + hint,
			&toolError{Code: "CONNECTION_ERROR", Message: "API request failed; check connectivity; " + mayHaveWritten}},
		{"timeout", "REQUEST_TIMEOUT: the call timed out; " + hint, context.DeadlineExceeded},
		{"cancelled", "REQUEST_CANCELLED: the call was cancelled; " + hint, context.Canceled},
		{"server_error", "INTERNAL_SERVER_ERROR: failed; " + hint,
			&api.APIError{Status: 500, Code: "INTERNAL_SERVER_ERROR", Message: "failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given: the failure of a create that was sent.
			call := apiRequest{sent: true, retryKey: "fixture-key"}
			// When
			result := errorResult(&hintedError{err: tc.cause, hint: call.retryKeyHint(tc.cause)})
			// Then: one instruction, the key's, named once.
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.Equal(t, tc.want, text.Text)
		})
	}
}

func TestRuntimeCreateRefusedBeforeSendingNamesNoKey(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When: the body is refused locally, after the key was assigned.
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": json.RawMessage(`{"wait_seconds":"x"}`)}})
	// Then: nothing was sent, so nothing may have been created.
	text := runtimeError(t, result, "BAD_REQUEST")
	require.Empty(t, upstream.requests())
	require.Equal(t, "BAD_REQUEST: wait_seconds must be an integer", text)
}

func TestRuntimeCreateKeepsBodyIdempotencyKey(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{"idempotency_key": "mine"}}})
	// Then: the body's key alone, so the header can never disagree with it.
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	require.Empty(t, requests[0].request.Header.Values("Idempotency-Key"))
	body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(requests[0].body))
	require.JSONEq(t, `"mine"`, string(body["idempotency_key"]))
}

func TestRuntimeCreateLifetimeFallbackSendsNewIdempotencyKey(t *testing.T) {
	// Given
	calls := 0
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		calls++
		if calls == 1 {
			return runtimeReply{status: 400, body: `{"code":"BAD_REQUEST","message":"timeout_seconds exceeds organization maximum","source":"DAYTONA_API"}`}
		}
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 2)
	// The changed request gets its own key, derived from the first: the
	// platform binds a key to one request.
	first := requests[0].request.Header.Get("Idempotency-Key")
	_, err := uuid.Parse(first)
	require.NoError(t, err, "key %q", first)
	require.Equal(t, first+":project-lifetime", requests[1].request.Header.Get("Idempotency-Key"))
}

func TestRuntimeCreateRepeatWithNamedKeyReturnsTheSandbox(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"generated", `{}`, ""},
		{"body", `{"idempotency_key":"mine"}`, "mine"},
		{"body with quote and backslash", `{"idempotency_key":"a\"b\\c"}`, `a"b\c`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given: the platform refuses the default lifetime, then creates
			// the sandbox for the resent create but loses its answer.
			platform := &idempotentPlatform{refuseDefaultLifetime: true, loseFirstAnswer: true}
			upstream := newRuntimeAPI(t, platform.reply)
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": json.RawMessage(tc.body)}})
			key := hintedKey(t, runtimeError(t, result, "SERVICE_UNAVAILABLE"))
			if tc.want != "" {
				require.Equal(t, tc.want, key)
			}
			created := platform.created(t)
			require.Len(t, created, 1)
			// When: the call is repeated with the key the failure named.
			repeat := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{"idempotency_key": key}}})
			// Then: the same sandbox comes back, and no second one exists.
			require.False(t, repeat.IsError, "%v", repeat.Content)
			out := runtimeDecode[Response](t, repeat.StructuredContent)
			require.Equal(t, created[0], runtimeDecode[map[string]any](t, out.Body)["id"])
			require.Equal(t, created, platform.created(t))
			requests := upstream.requests()
			require.Len(t, requests, 4)
			body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(requests[3].body))
			require.JSONEq(t, strconv.Quote(key+":project-lifetime"), string(body["idempotency_key"]))
		})
	}
}

func TestFallbackKeyStaysWithinKeyLimit(t *testing.T) {
	long := strings.Repeat("k", 256)
	key := fallbackKey(long)
	require.LessOrEqual(t, len(key), 256)
	require.True(t, strings.HasPrefix(key, "project-lifetime:sha256:"), key)
	require.Equal(t, key, fallbackKey(long))
	require.NotEqual(t, key, fallbackKey(long[1:]))
}

func TestRuntimeCreateRefusesInvalidBodyKey(t *testing.T) {
	long, err := json.Marshal(strings.Repeat("k", 257))
	require.NoError(t, err)
	for _, raw := range []string{`""`, `"  "`, `5`, `{}`, string(long), `" key"`, `"key "`, `"caf\u00e9"`, `"a\tb"`, `"a\nb"`} {
		t.Run(raw, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 202, body: runtimeCreated}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": json.RawMessage(`{"idempotency_key":` + raw + `}`)}})
			// Then: refused before anything is sent.
			text := runtimeError(t, result, "BAD_REQUEST")
			require.Contains(t, text, "idempotency_key must")
			require.Empty(t, upstream.requests())
		})
	}
}

func TestRuntimeForkRepeatWithNamedKeyReturnsTheFork(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"generated", map[string]any{"memory": false}},
		{"body", map[string]any{"memory": false, "idempotency_key": "mine"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given: the platform creates the fork but loses its answer.
			platform := &idempotentPlatform{loseFirstAnswer: true}
			upstream := newRuntimeAPI(t, platform.reply)
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), regional: upstream.client(), kind: "api_key", writes: true})
			fork := func(body map[string]any) *mcp.CallToolResult {
				return runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
					Arguments: map[string]any{"operation": "fork_sandbox",
						"path_params": map[string]string{"sandbox_id": "sbx_source"}, "body": body}})
			}
			key := hintedKey(t, runtimeError(t, fork(tc.body), "SERVICE_UNAVAILABLE"))
			if tc.name == "body" {
				require.Equal(t, "mine", key)
			}
			created := platform.created(t)
			require.Len(t, created, 1)
			// When: the same fork is repeated with the key the failure named.
			repeat := fork(map[string]any{"memory": false, "idempotency_key": key})
			// Then: the original fork comes back, and no second one exists.
			require.False(t, repeat.IsError, "%v", repeat.Content)
			out := runtimeDecode[map[string]any](t, runtimeDecode[Response](t, repeat.StructuredContent).Body)
			require.Equal(t, created[0], out["id"])
			require.Equal(t, "sbx_source", out["forked_from"])
			require.Equal(t, created, platform.created(t))
		})
	}
}

func TestRuntimeCreateHintSurvivesLongUpstreamMessage(t *testing.T) {
	// Given: an error message longer than a tool result may carry.
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		raw, err := json.Marshal(map[string]string{"code": "INTERNAL_SERVER_ERROR",
			"message": strings.Repeat("x", 20000), "source": "DAYTONA_API"})
		if err != nil {
			t.Error(err)
		}
		return runtimeReply{status: 500, body: string(raw)}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{}}})
	// Then: the message is shortened, never the key.
	key := upstream.requests()[0].request.Header.Get("Idempotency-Key")
	text := runtimeError(t, result, "INTERNAL_SERVER_ERROR")
	require.LessOrEqual(t, len([]rune(text)), 10000)
	require.True(t, strings.HasSuffix(text, `body idempotency_key "`+key+`" to get it instead of a second one`), text[len(text)-200:])
}

func TestRuntimeCreateFailureNamesKeyOnlyWhenCreateMayExist(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		hinted bool
	}{
		{"server_error", 503, true},
		{"request_timeout", 408, true},
		{"refused", 409, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: tc.status, body: `{"code":"FIXTURE","message":"failed","source":"DAYTONA_API"}`}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{}}})
			// Then
			require.True(t, result.IsError)
			requests := upstream.requests()
			require.Len(t, requests, 1)
			key := requests[0].request.Header.Get("Idempotency-Key")
			text := runtimeError(t, result, "FIXTURE")
			require.Equal(t, tc.hinted, strings.Contains(text, `idempotency_key "`+key+`"`), text)
		})
	}
}

func TestRuntimeCreateAcceptsLongestBodyKey(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	key := strings.Repeat("k", 256)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{"idempotency_key": key}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(requests[0].body))
	require.JSONEq(t, strconv.Quote(key), string(body["idempotency_key"]))
}

func TestCreateHintNeverRewritesAnAPIMessage(t *testing.T) {
	// Given: an API message that happens to end with the SDK's own advice.
	call := apiRequest{sent: true, retryKey: "fixture-key"}
	cause := &api.APIError{Status: 500, Code: "INTERNAL_SERVER_ERROR", Message: "upstream: " + mayHaveWritten}
	// When
	result := errorResult(&hintedError{err: cause, hint: call.retryKeyHint(cause)})
	// Then: the API's text stays as it was, and the hint follows it.
	text, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.Equal(t, "INTERNAL_SERVER_ERROR: upstream: "+mayHaveWritten+"; "+call.retryKeyHint(cause), text.Text)
}

func TestRuntimeRequiredHeaderAgreesWithBodyKey(t *testing.T) {
	// Given: a create whose contract requires the header, with a body key,
	// whose default lifetime is refused once.
	op, exists := apiindex.Lookup("create_sandbox")
	require.True(t, exists)
	op.ID = "create_header_fixture"
	op.Parameters = append(append([]apiindex.Parameter(nil), op.Parameters...), apiindex.Parameter{
		Name: "Idempotency-Key", In: "header", Required: true, Schema: &apiindex.Schema{Type: "string"},
	})
	calls := 0
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		calls++
		if calls == 1 {
			return runtimeReply{status: 400, body: `{"code":"BAD_REQUEST","message":"timeout_seconds exceeds organization maximum","source":"DAYTONA_API"}`}
		}
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	deps := &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true}
	session := runtimeFixtureSession(t, executor{deps: deps, operations: []apiindex.Operation{op}}, 45*time.Second)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": op.ID, "body": map[string]any{"idempotency_key": "mine"}}})
	// Then: header and body name the same key on both requests.
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 2)
	for i, want := range []string{"mine", "mine:project-lifetime"} {
		require.Equal(t, want, requests[i].request.Header.Get("Idempotency-Key"))
		body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(requests[i].body))
		require.JSONEq(t, strconv.Quote(want), string(body["idempotency_key"]))
	}
}

func TestRuntimeCreateConnectionFailureNamesKeyOnlyOnceWritten(t *testing.T) {
	for _, tc := range []struct {
		name   string
		hinted bool
		server func(t *testing.T) string
	}{
		{"refused", false, func(t *testing.T) string {
			// A listener closed before the call: no connection, nothing written.
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			address := listener.Addr().String()
			require.NoError(t, listener.Close())
			return "http://" + address
		}},
		{"cut_after_request", true, func(t *testing.T) string {
			// The API reads the create, then the connection drops.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
			}))
			t.Cleanup(server.Close)
			return server.URL
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			client := api.New(tc.server(t), "fixture-bearer", "test")
			client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			session := runtimeSession(t, &runtimeDeps{home: client, kind: "api_key", writes: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{"idempotency_key": "mine"}}})
			// Then
			text := runtimeError(t, result, "CONNECTION_ERROR")
			require.Equal(t, tc.hinted, strings.Contains(text, `idempotency_key "mine"`), text)
			if !tc.hinted {
				require.Contains(t, text, mayHaveWritten)
			}
		})
	}
}
