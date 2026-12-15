// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyedCredentials is wireCredentials with its own API key, so one upstream
// can answer each connection's project differently.
type keyedCredentials struct {
	*wireCredentials
	key string
}

func (c *keyedCredentials) API(ctx context.Context) (*api.Client, error) {
	client := api.New(c.base, c.key, "test")
	creds.SetIdentity(ctx, client)
	return client, nil
}

func (c *keyedCredentials) APIForRegion(ctx context.Context, base string) (*api.Client, error) {
	client, err := c.API(ctx)
	if err != nil {
		return nil, err
	}
	return client.WithBaseURL(base), nil
}

func keyedRuntime(t *testing.T, base, key string) *Runtime {
	t.Helper()
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("unexpected request to the unused upstream: %s %s", req.Method, req.URL)
		w.WriteHeader(http.StatusInternalServerError)
	})
	credential := &keyedCredentials{wireCredentials: &wireCredentials{base: base}, key: key}
	credential.resolver = creds.NewSandboxResolver(credential)
	runtime.Credentials = credential
	return runtime
}

// Two connections share the process-wide State. The same sandbox argument
// resolves, for each connection's project, to a different sandbox behind the
// same toolbox route: neither may reuse the other's sandbox metadata.
func TestSandboxStateIsKeyedByTheResolvedSandbox(t *testing.T) {
	// Given: one upstream where "dev" is sandbox a for key-a and b for key-b.
	daemons := map[string]*sandboxtest.Daemon{"a": sandboxtest.New(t), "b": sandboxtest.New(t)}
	daemons["a"].SetInfo(sandboxtest.Info{WorkDir: "/workspace", UserHomeDir: "/root"})
	daemons["a"].PutFile("/workspace/notes.txt", []byte("from a"))
	daemons["b"].SetInfo(sandboxtest.Info{WorkDir: "/srv", UserHomeDir: "/root"})
	daemons["b"].PutFile("/srv/notes.txt", []byte("from b"))
	proxies := map[string]http.HandlerFunc{"a": forwardDaemon(t, daemons["a"]), "b": forwardDaemon(t, daemons["b"])}
	runtimeA := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		project := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer key-")
		switch {
		case req.URL.Path == "/sandboxes/dev":
			_, err := fmt.Fprintf(w, `{"id":%q,"class":"linux","status":"running","region_id":"r","toolbox_proxy_url":"http://%s/proxy"}`, project, req.Host)
			assert.NoError(t, err)
		case req.URL.Path == "/sandboxes/dev/access-token":
			_, err := fmt.Fprintf(w, `{"access_token":"token-%s","expires_at":%q}`, project, time.Now().Add(time.Hour).Format(time.RFC3339))
			assert.NoError(t, err)
		case strings.HasPrefix(req.URL.Path, "/proxy/"):
			sandbox, _, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/proxy/"), "/")
			assert.Equal(t, "Bearer token-"+sandbox, req.Header.Get("Authorization"))
			// forwardDaemon strips the fixture's /proxy/s1 prefix.
			forward := req.Clone(req.Context())
			forward.URL.Path = "/proxy/s1" + strings.TrimPrefix(req.URL.Path, "/proxy/"+sandbox)
			forward.URL.RawPath = ""
			proxies[sandbox].ServeHTTP(w, forward)
		default:
			t.Errorf("unexpected upstream request: %s %s", req.Method, req.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	base := runtimeA.Credentials.(*wireCredentials).base
	shared := runtimeA.State
	runtimeA = keyedRuntime(t, base, "key-a")
	runtimeB := keyedRuntime(t, base, "key-b")
	runtimeA.State, runtimeB.State = shared, shared
	clientA, _ := sandboxTestClient(t, runtimeA)
	clientB, _ := sandboxTestClient(t, runtimeB)
	read := func(client *mcp.ClientSession) string {
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "sandbox_read_file",
			Arguments: map[string]any{"sandbox": "dev", "path": "notes.txt"}})
		require.NoError(t, err)
		require.False(t, result.IsError, sandboxText(result))
		return sandboxText(result)
	}
	infoReads := func(daemon *sandboxtest.Daemon) int {
		count := 0
		for _, request := range daemon.Requests() {
			if request.Path == "/info" {
				count++
			}
		}
		return count
	}

	// When: each connection reads a relative path in "its" dev.
	textA := read(clientA)
	textB := read(clientB)

	// Then: each read its own sandbox's working directory.
	require.Contains(t, textA, "from a")
	require.Contains(t, textB, "from b")
	require.Equal(t, 1, infoReads(daemons["a"]))
	require.Equal(t, 1, infoReads(daemons["b"]))

	// When: a's connection forgets the sandbox it resolved.
	runtimeA.forgetSandbox("dev", "a")
	require.Contains(t, read(clientA), "from a")
	require.Contains(t, read(clientB), "from b")

	// Then: only a's metadata is read again.
	require.Equal(t, 2, infoReads(daemons["a"]))
	require.Equal(t, 1, infoReads(daemons["b"]))
}
