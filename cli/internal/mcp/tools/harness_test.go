// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/toolbox"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

type wireCredentials struct {
	base     string
	resolver *creds.SandboxResolver
}

func (c *wireCredentials) API(ctx context.Context) (*api.Client, error) {
	client := api.New(c.base, "project-key", "test")
	creds.SetIdentity(ctx, client)
	return client, nil
}
func (c *wireCredentials) APIForRegion(ctx context.Context, base string) (*api.Client, error) {
	client, err := c.API(ctx)
	if err != nil {
		return nil, err
	}
	return client.WithBaseURL(base), nil
}
func (c *wireCredentials) Sandbox(ctx context.Context, id string) (creds.SandboxAccess, error) {
	return c.resolver.Sandbox(ctx, id)
}
func (*wireCredentials) Kind() creds.Kind       { return creds.KindAPIKey }
func (*wireCredentials) Project() creds.Project { return creds.Project{ID: "project", OrgID: "org"} }
func (*wireCredentials) InvalidateAPI(string)   {}
func (c *wireCredentials) InvalidateSandbox(id, token string) {
	c.resolver.InvalidateSandbox(id, token)
}
func (c *wireCredentials) ForgetSandbox(id string) { c.resolver.ForgetSandbox(id) }

func testRuntime(t *testing.T, handler http.HandlerFunc) *Runtime {
	t.Helper()
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)
	credential := &wireCredentials{base: upstream.URL}
	credential.resolver = creds.NewSandboxResolver(credential)
	pool := toolbox.NewPool(t.Context(), toolbox.Config{AllowPrivateDial: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}})
	t.Cleanup(pool.CloseIdleConnections)
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	t.Cleanup(state.Close)
	return &Runtime{Credentials: credential, Pool: pool, State: state,
		HoldResult: func(_ context.Context, _ *mcp.CallToolRequest, result sandboxtools.Result) { t.Cleanup(result.Release) },
		Workdirs:   creds.NewCache[string, WorkingDirectory](10000),
		Limits:     creds.NewCache[string, int64](10000), Catalogs: creds.NewCache[string, *workload.CatalogCache](10000)}
}

func projectClient(t *testing.T, runtime *Runtime) (*mcp.ClientSession, map[string]*mcp.Tool) {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	require.NoError(t, RegisterProject(server, runtime))
	return clientForServer(t, server)
}

func clientForServer(t *testing.T, server *mcp.Server) (*mcp.ClientSession, map[string]*mcp.Tool) {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ss.Close()) })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cs.Close()) })
	list, err := cs.ListTools(t.Context(), nil)
	require.NoError(t, err)
	definitions := map[string]*mcp.Tool{}
	for _, tool := range list.Tools {
		definitions[tool.Name] = tool
	}
	return cs, definitions
}

func callProject(t *testing.T, client *mcp.ClientSession, definition *mcp.Tool, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: definition.Name, Arguments: args})
	require.NoError(t, err)
	characters, err := sandboxtools.ResultCharacters(result)
	require.NoError(t, err)
	require.LessOrEqual(t, characters, ResultBudget)
	if definition.OutputSchema == nil {
		require.Nil(t, result.StructuredContent)
		return result
	}
	if !result.IsError {
		data, err := json.Marshal(definition.OutputSchema)
		require.NoError(t, err)
		var schema jsonschema.Schema
		require.NoError(t, json.Unmarshal(data, &schema))
		resolved, err := schema.Resolve(nil)
		require.NoError(t, err)
		body, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		var object any
		require.NoError(t, json.Unmarshal(body, &object))
		require.NoError(t, resolved.Validate(object))
		var text string
		for _, content := range result.Content {
			if c, ok := content.(*mcp.TextContent); ok {
				text += c.Text
			}
		}
		require.JSONEq(t, string(body), text)
	}
	return result
}
