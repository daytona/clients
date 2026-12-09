// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func toolRequest(target, name, arguments string) *http.Request {
	request := protocolRequest(target, "tools/call", "2026-07-28")
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{
		"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"codex","version":"1"}},
		"name":` + strconv.Quote(name) + `,"arguments":` + arguments + `}}`
	request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	request.Header.Set("Mcp-Name", name)
	return request
}

func TestHTTPAPIRequestsAttestCurrentCallerNotSpoofedHeaders(t *testing.T) {
	// Given.
	now := time.Now()
	headers := make(chan http.Header, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		authHash := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		mac := hmac.New(sha256.New, make([]byte, 32))
		fmt.Fprintf(mac, "v1\n%d\n%s\n%s\n%s\n%x", now.Unix(), r.Method, r.RequestURI, r.Header.Get("X-Daytona-Client-IP"), authHash)
		want := fmt.Sprintf("v1;t=%d;mac=%s", now.Unix(), hex.EncodeToString(mac.Sum(nil)))
		if r.Header.Get("X-Daytona-Relay") != want {
			t.Error("incorrect relay MAC")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api-keys/current":
			keyAPI(w, r)
		case "/sandboxes/search":
			fmt.Fprint(w, `{"sandboxes":[],"total":0,"total_relation":"eq"}`)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer upstream.Close()
	config := testConfig(upstream.URL)
	config.RelaySecret = strings.Repeat("00", 32)
	config.Now = func() time.Time { return now }
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	defer handler.Close()
	// When: the same cached credential moves between client addresses.
	for _, caller := range []string{"192.0.2.10:12345", "198.51.100.7:54321"} {
		request := toolRequest("https://mcp.example/mcp", "sandbox_list", `{}`)
		request.RemoteAddr = caller
		request.Header.Set("X-Forwarded-For", "203.0.113.99")
		request.Header.Set("X-Daytona-Client-IP", "203.0.113.99")
		request.Header.Set("X-Daytona-Relay", "forged")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		require.NotContains(t, recorder.Body.String(), `"isError":true`)
	}
	// Then: lookup + first tool use the first peer; second tool uses the new peer.
	for _, caller := range []string{"192.0.2.10", "192.0.2.10", "198.51.100.7"} {
		got := <-headers
		require.Equal(t, caller, got.Get("X-Daytona-Client-IP"))
		require.Empty(t, got.Get("X-Forwarded-For"))
		require.Equal(t, "mcp", got.Get("X-Daytona-Source"))
	}
}

func TestUnknownCallerRefusesAPIKeyBeforeLookup(t *testing.T) {
	// Given.
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unknown caller reached API") }))
	defer upstream.Close()
	config := testConfig(upstream.URL)
	config.Policy.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	var logs bytes.Buffer
	config.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	defer handler.Close()
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	// Then: the request's own fault is logged as a warning, not an outage.
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Contains(t, logs.String(), `"level":"WARN","msg":"mcp caller address unknown"`)
	require.NotContains(t, logs.String(), `"level":"ERROR"`)
}

func TestHTTPNeverRetriesRejectedAPIKeyToolRequest(t *testing.T) {
	// Given.
	var calls atomic.Int32
	handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api-keys/current" {
			keyAPI(w, r)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"source":"DAYTONA_API","code":"UNAUTHORIZED","message":"revoked"}`)
	}))
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, toolRequest("https://mcp.example/mcp", "sandbox_list", `{}`))
	// Then.
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"isError":true`)
	require.Equal(t, int32(1), calls.Load())
}

func TestHTTPRejectsOversizedRequestBody(t *testing.T) {
	// Given.
	handler := testHandler(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("declared oversized request caused authentication work")
	}))
	request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	request.Body = io.NopCloser(bytes.NewReader(bytes.Repeat([]byte(" "), (4<<20)+1)))
	request.ContentLength = (4 << 20) + 1
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, request)
	// Then.
	require.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
}

func TestServeAnswersAToolItDoesNotListAndKeepsServing(t *testing.T) {
	// Given: a server reached with a valid key, without API writes.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api-keys/current":
			keyAPI(w, r)
		case "/sandboxes/search":
			fmt.Fprint(w, `{"sandboxes":[],"total":0,"total_relation":"eq"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	handler, err := New(t.Context(), testConfig(upstream.URL))
	require.NoError(t, err)
	defer handler.Close()
	// When: a client calls the write tool this connection does not list.
	unknown := httptest.NewRecorder()
	handler.ServeHTTP(unknown, toolRequest("https://mcp.example/mcp", "daytona_api_write", `{}`))
	// Then: it gets the SDK's JSON-RPC error, and the next call is served.
	require.Contains(t, unknown.Body.String(), `"error":{"code":-32602,"message":"unknown tool \"daytona_api_write\""}`)
	next := httptest.NewRecorder()
	handler.ServeHTTP(next, toolRequest("https://mcp.example/mcp", "sandbox_list", `{}`))
	require.Equal(t, http.StatusOK, next.Code, next.Body.String())
	require.Contains(t, next.Body.String(), `"result":`)
}
