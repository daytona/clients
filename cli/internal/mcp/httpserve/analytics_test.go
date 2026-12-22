// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/creds"
)

// ingestion is a fake PostHog ingestion endpoint that keeps every event body.
type ingestion struct {
	mu     sync.Mutex
	bodies []string
}

func (i *ingestion) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var reader io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(r.Body)
		if err == nil {
			reader = gz
		}
	}
	body, _ := io.ReadAll(reader)
	i.mu.Lock()
	i.bodies = append(i.bodies, string(body))
	i.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (i *ingestion) events(t *testing.T) []map[string]any {
	t.Helper()
	i.mu.Lock()
	defer i.mu.Unlock()
	var events []map[string]any
	for _, body := range i.bodies {
		var batch struct {
			Batch []map[string]any `json:"batch"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &batch), body)
		events = append(events, batch.Batch...)
	}
	return events
}

func (i *ingestion) raw() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return strings.Join(i.bodies, "\n")
}

func TestAnalyticsIsOffWithoutAToken(t *testing.T) {
	// When.
	recorder, err := newAnalytics(AnalyticsConfig{}, "2.11.0", slog.New(slog.DiscardHandler))
	// Then.
	require.NoError(t, err)
	require.Nil(t, recorder)
	recorder.close() // A nil recorder closes as a no-op.
}

func TestAnalyticsSendsOnlyCallMetadata(t *testing.T) {
	// Given: a recorder pointed at a fake ingestion endpoint.
	sink := &ingestion{}
	server := httptest.NewServer(sink)
	defer server.Close()
	recorder, err := newAnalytics(AnalyticsConfig{Token: "phc_test", Host: server.URL}, "2.11.0", slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	identity := creds.LogIdentity{Kind: creds.KindOAuth, ID: "user_123", OrgID: "org-456"}
	middleware := recorder.middleware(identity, ConnectionOptions{APIWrites: true})
	succeed := middleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "private-output"}}}, nil
	})
	fail := middleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return nil, errors.New("private-error repeating private-command")
	})
	call := func(name string) *mcp.CallToolRequest {
		return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
			Name:      name,
			Arguments: []byte(`{"sandbox":"s1","command":"private-command","env":{"API_TOKEN":"private-token","DB":"private-env"}}`),
		}}
	}
	// When.
	_, err = succeed(t.Context(), "tools/call", call("sandbox_exec"))
	require.NoError(t, err)
	_, err = fail(t.Context(), "tools/call", call("sandbox_exec"))
	require.Error(t, err)
	recorder.close()
	// Then: two tool-call events with metadata only, and nothing else.
	events := sink.events(t)
	require.Len(t, events, 2)
	outcomes := map[any]int{}
	for _, event := range events {
		require.Equal(t, "$mcp_tool_call", event["event"])
		require.Equal(t, "user_123", event["distinct_id"])
		properties, ok := event["properties"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "sandbox_exec", properties["$mcp_tool_name"])
		require.Equal(t, "daytona-mcp", properties["$mcp_server_name"])
		require.Equal(t, "2.11.0", properties["$mcp_server_version"])
		require.Equal(t, "oauth", properties["daytona_credential"])
		require.Equal(t, "project", properties["daytona_mcp_mode"])
		require.Equal(t, true, properties["daytona_api_writes"])
		require.Equal(t, true, properties["daytona_api"])
		require.Equal(t, map[string]any{"organization": "org-456"}, properties["$groups"])
		require.Equal(t, map[string]any{"process_person_profile": false}, event["options"])
		outcomes[properties["$mcp_is_error"]]++
		if properties["$mcp_is_error"] == true {
			require.Equal(t, "Tool sandbox_exec returned an error", properties["$mcp_error_message"])
		} else {
			require.NotContains(t, properties, "$mcp_error_message")
		}
		require.Equal(t, true, properties["$geoip_disable"])
		for _, key := range []string{"$mcp_parameters", "$mcp_response", "$mcp_intent", "$mcp_llm_model", "$mcp_conversation_id", "$set"} {
			require.NotContains(t, properties, key)
		}
	}
	require.Equal(t, map[any]int{false: 1, true: 1}, outcomes, "one success and one failure")
	for _, private := range []string{"private-output", "private-command", "private-token", "private-env", "private-error"} {
		require.NotContains(t, sink.raw(), private)
	}
}

func TestAnalyticsRecordsTheErrorCodeAndNeverErrorText(t *testing.T) {
	// Given: one connection's middleware, whose handler fails in several ways.
	failed := func(meta mcp.Meta) *mcp.CallToolResult {
		return &mcp.CallToolResult{IsError: true, Meta: meta,
			Content: []mcp.Content{&mcp.TextContent{Text: "private-error"}}}
	}
	cases := []struct {
		name   string
		result *mcp.CallToolResult
		err    error
		code   any // nil: the event carries no error code.
	}{
		{"tool error with a code", failed(mcp.Meta{"com.daytona/error_code": "NOT_FOUND"}), nil, "NOT_FOUND"},
		{"tool error without a code", failed(nil), nil, "UNKNOWN"},
		{"text in place of a code", failed(mcp.Meta{"com.daytona/error_code": "private-detail in the code"}), nil, "UNKNOWN"},
		{"deadline", nil, context.DeadlineExceeded, "REQUEST_TIMEOUT"},
		{"cancelled", nil, context.Canceled, "REQUEST_CANCELLED"},
		{"protocol error", nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "private-error"}, "-32602"},
		{"handler error", nil, errors.New("private-error"), "INTERNAL_ERROR"},
		// The tool-call log counts a call that returns no result as failed.
		{"no result", nil, nil, "INTERNAL_ERROR"},
		// Last, so a code left on the connection's shared properties shows here.
		{"success", &mcp.CallToolResult{}, nil, nil},
	}
	sink := &ingestion{}
	server := httptest.NewServer(sink)
	defer server.Close()
	recorder, err := newAnalytics(AnalyticsConfig{Token: "phc_test", Host: server.URL}, "2.11.0", slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	current := 0
	handler := recorder.middleware(creds.LogIdentity{Kind: creds.KindOAuth, ID: "user_123"}, ConnectionOptions{})(
		func(context.Context, string, mcp.Request) (mcp.Result, error) {
			if tc := cases[current]; tc.err != nil {
				return nil, tc.err
			}
			return cases[current].result, nil
		})
	// When: each case is one tool call, named by its position.
	for i, tc := range cases {
		current = i
		_, err := handler(t.Context(), "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
			Name: "tool_" + strconv.Itoa(i), Arguments: []byte(`{}`)}})
		require.Equal(t, tc.err, err, tc.name)
	}
	recorder.close()
	// Then: a failed call carries its bounded code, and a success carries none.
	codes := map[string]any{}
	for _, event := range sink.events(t) {
		properties, ok := event["properties"].(map[string]any)
		require.True(t, ok)
		name, ok := properties["$mcp_tool_name"].(string)
		require.True(t, ok)
		codes[name] = properties["daytona_error_code"]
		if properties["$mcp_is_error"] == true {
			require.NotNil(t, properties["daytona_error_code"], name)
		}
	}
	require.Len(t, codes, len(cases))
	for i, tc := range cases {
		require.Equal(t, tc.code, codes["tool_"+strconv.Itoa(i)], tc.name)
	}
	require.NotContains(t, sink.raw(), "private-")
}

func TestAnalyticsRecordsAnUnlistedToolWithoutAPersonProfile(t *testing.T) {
	// Given: a server with one tool, the analytics middleware, and a client.
	sink := &ingestion{}
	ingest := httptest.NewServer(sink)
	defer ingest.Close()
	recorder, err := newAnalytics(AnalyticsConfig{Token: "phc_test", Host: ingest.URL}, "2.11.0", slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	instance := mcp.NewServer(&mcp.Implementation{Name: "analytics-test", Version: "1"}, nil)
	mcp.AddTool(instance, &mcp.Tool{Name: "sandbox_list"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	identity := creds.LogIdentity{Kind: creds.KindOAuth, ID: "user_123", OrgID: "org-456"}
	instance.AddReceivingMiddleware(recorder.middleware(identity, ConnectionOptions{}))
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := instance.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "analytics-client", Version: "1"}, nil).
		Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	// When: the client calls a tool the server does not list.
	_, err = session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "daytona_api_write", Arguments: map[string]any{"operation": "private-operation"}})
	require.Error(t, err)
	require.NoError(t, session.Close())
	require.NoError(t, serverSession.Wait())
	recorder.close()
	// Then: one event names the tool and the caller, with no person profile.
	events := sink.events(t)
	require.Len(t, events, 1)
	require.Equal(t, "$mcp_unknown_tool", events[0]["event"])
	require.Equal(t, "user_123", events[0]["distinct_id"])
	require.Equal(t, map[string]any{"process_person_profile": false}, events[0]["options"])
	properties, ok := events[0]["properties"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "daytona_api_write", properties["$mcp_tool_name"])
	require.Equal(t, map[string]any{"organization": "org-456"}, properties["$groups"])
	for _, key := range []string{"$mcp_parameters", "$mcp_response", "$set"} {
		require.NotContains(t, properties, key)
	}
	require.NotContains(t, sink.raw(), "private-operation")
}

func TestAnalyticsRecordsWhetherTheConnectionListsTheAPITools(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options ConnectionOptions
		listed  bool
	}{
		{"default", ConnectionOptions{}, true},
		{"api=0", ConnectionOptions{NoAPI: true}, false},
		{"one sandbox", ConnectionOptions{Sandbox: "s1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given.
			sink := &ingestion{}
			server := httptest.NewServer(sink)
			defer server.Close()
			recorder, err := newAnalytics(AnalyticsConfig{Token: "phc_test", Host: server.URL}, "2.11.0", slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			identity := creds.LogIdentity{Kind: creds.KindOAuth, ID: "user_123", OrgID: "org-456"}
			succeed := recorder.middleware(identity, tc.options)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
				return &mcp.CallToolResult{}, nil
			})
			// When.
			_, err = succeed(t.Context(), "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_exec", Arguments: []byte(`{}`)}})
			require.NoError(t, err)
			recorder.close()
			// Then: the property says whether the connection lists the API tools.
			events := sink.events(t)
			require.Len(t, events, 1)
			properties, ok := events[0]["properties"].(map[string]any)
			require.True(t, ok)
			require.Equal(t, tc.listed, properties["daytona_api"])
			require.Equal(t, false, properties["daytona_api_writes"])
		})
	}
}

func TestAnalyticsAddsNoArgumentsToToolSchemas(t *testing.T) {
	// Given.
	recorder, err := newAnalytics(AnalyticsConfig{Token: "phc_test", Host: "http://127.0.0.1:1"}, "2.11.0", slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	defer recorder.close()
	listed := &mcp.ListToolsResult{Tools: []*mcp.Tool{{
		Name:        "sandbox_list",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"limit": map[string]any{"type": "integer"}}},
	}}}
	list := recorder.middleware(creds.LogIdentity{}, ConnectionOptions{})(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return listed, nil
	})
	// When.
	result, err := list(t.Context(), "tools/list", &mcp.ListToolsRequest{Params: &mcp.ListToolsParams{}})
	// Then.
	require.NoError(t, err)
	schema, err := json.Marshal(result.(*mcp.ListToolsResult).Tools[0].InputSchema)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"object","properties":{"limit":{"type":"integer"}}}`, string(schema))
}

func TestUnreachablePostHogNeverDelaysToolCallsOrShutdown(t *testing.T) {
	// Given: an ingestion endpoint that never answers.
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer hung.Close()
	defer close(release)
	recorder, err := newAnalytics(AnalyticsConfig{Token: "phc_test", Host: hung.URL}, "2.11.0", slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	handler := recorder.middleware(creds.LogIdentity{ID: "user_123"}, ConnectionOptions{})(
		func(context.Context, string, mcp.Request) (mcp.Result, error) { return &mcp.CallToolResult{}, nil })
	// When: tool calls run while PostHog hangs, then the server shuts down.
	started := time.Now()
	for range 200 {
		_, err := handler(t.Context(), "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_list", Arguments: []byte(`{}`)}})
		require.NoError(t, err)
	}
	calls := time.Since(started)
	closed := make(chan struct{})
	go func() {
		recorder.close()
		close(closed)
	}()
	// Then: the calls never waited on PostHog, and shutdown is bounded.
	require.Less(t, calls, 2*time.Second)
	select {
	case <-closed:
	case <-time.After(analyticsShutdownTimeout + 3*time.Second):
		t.Fatal("shutdown waited on an unreachable PostHog beyond its limit")
	}
}
