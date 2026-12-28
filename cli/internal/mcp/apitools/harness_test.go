// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

type runtimeDeps struct {
	home, regional *api.Client
	kind           string
	writes, hosted bool
	maximum        int64
	limitsErr      error
	detail         gen.Sandbox
	apiCalls       atomic.Int64
	resolveCalls   atomic.Int64
	limitCalls     atomic.Int64
}

func (d *runtimeDeps) API(context.Context) (*api.Client, error) {
	d.apiCalls.Add(1)
	if d.home == nil {
		return nil, errors.New("unexpected API dependency")
	}
	return d.home, nil
}

func (d *runtimeDeps) Resolve(context.Context, string) (workload.ResolvedSandbox, error) {
	d.resolveCalls.Add(1)
	return workload.ResolvedSandbox{Client: d.regional, Detail: d.detail}, nil
}

func (d *runtimeDeps) CredentialKind() string { return d.kind }
func (d *runtimeDeps) WritesEnabled() bool    { return d.writes }
func (d *runtimeDeps) HTTPTransport() bool    { return d.hosted }
func (d *runtimeDeps) LifetimeMaximum(context.Context) (int64, error) {
	d.limitCalls.Add(1)
	return d.maximum, d.limitsErr
}

type runtimeReply struct {
	status  int
	body    string
	headers http.Header
}

type runtimeRequest struct {
	request *http.Request
	body    []byte
}

type runtimeAPI struct {
	server *httptest.Server
	mu     sync.Mutex
	seen   []runtimeRequest
}

func newRuntimeAPI(t *testing.T, reply func(*http.Request, []byte) runtimeReply) *runtimeAPI {
	t.Helper()
	router := runtimeContract(t)
	upstream := &runtimeAPI{}
	upstream.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		upstream.mu.Lock()
		upstream.seen = append(upstream.seen, runtimeRequest{r.Clone(r.Context()), body})
		upstream.mu.Unlock()
		answer := reply(r, body)
		validateRuntimeExchange(t, router, runtimeRequest{r, body}, answer)
		for name, values := range answer.headers {
			w.Header()[name] = values
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		if _, err := io.WriteString(w, answer.body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(upstream.server.Close)
	return upstream
}

func (a *runtimeAPI) client() *api.Client {
	client := api.New(a.server.URL, "fixture-bearer", "test")
	client.HTTP = a.server.Client()
	return client
}

func (a *runtimeAPI) requests() []runtimeRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]runtimeRequest(nil), a.seen...)
}

func runtimeSession(t *testing.T, deps *runtimeDeps) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "runtime-test", Version: "1"}, nil)
	Register(server, deps)
	return connectRuntimeServer(t, server)
}

func connectRuntimeServer(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ss.Close()) })
	client := mcp.NewClient(&mcp.Implementation{Name: "runtime-client", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cs.Close()) })
	return cs
}

func runtimeCall(t *testing.T, session *mcp.ClientSession, params *mcp.CallToolParams) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, params)
	require.NoError(t, err)
	return result
}

func runtimeDecode[T any](t *testing.T, value any) T {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	var result T
	require.NoError(t, json.Unmarshal(raw, &result))
	return result
}

func runtimeError(t *testing.T, result *mcp.CallToolResult, code string) string {
	t.Helper()
	require.True(t, result.IsError)
	require.Equal(t, code, result.Meta["com.daytona/error_code"])
	require.NotEmpty(t, result.Content)
	text, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	return text.Text
}

const runtimeCreated = `{"id":"sbx_fixture","name":"fixture","status":"pending","toolbox_proxy_url":"https://tools.example.test","region_id":"us","wait_cap_seconds":0}`
const runtimeAccepted = `{"id":"sbx_fixture","status":"pending","version":1,"start_pending":true}`
const runtimeReservation = `{"id":"res_fixture","org_id":"00000000-0000-4000-8000-000000000001","project_id":"00000000-0000-4000-8000-000000000002","region_id":"earth","status":"active","origin":"explicit","auto_renew":false,"slots_used":0,"period_n":1,"period_seconds":86400,"renewal_pending":false,"created_at":"2026-01-01T00:00:00Z","resources_used":{"cores":0,"memory_mib":0,"disk_mib":0}}`
