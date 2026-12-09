// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyEnvironmentIsStdioOnly(t *testing.T) {
	// Go memoizes the proxy environment, so an isolated process is necessary to
	// exercise real environment lookup independently of shuffled API tests.
	if os.Getenv("DAYTONA_MCP_PROXY_TEST_CHILD") != "1" {
		executable, err := os.Executable()
		require.NoError(t, err)
		command := exec.CommandContext(t.Context(), executable, "-test.run=^TestProxyEnvironmentIsStdioOnly$")
		command.Env = append(os.Environ(), "DAYTONA_MCP_PROXY_TEST_CHILD=1")
		output, err := command.CombinedOutput()
		require.NoError(t, err, string(output))
		return
	}

	// Given: a configured proxy on loopback and a public HTTP target explicitly
	// admitted for local-stack use; the target is unreachable without the proxy.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, "http://203.0.113.10/toolbox/info", req.URL.String())
		assert.Equal(t, "Bearer sandbox", req.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "proxied")
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("REQUEST_METHOD", "")
	pool := NewPool(t.Context(), Config{
		Stdio:            true,
		AllowPrivateDial: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")},
	})
	defer pool.CloseIdleConnections()
	daemon, err := pool.Daemon(creds.SandboxAccess{URL: "http://203.0.113.10/toolbox", Token: "sandbox"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/info", nil)
	require.NoError(t, err)

	// When.
	response, err := daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})

	// Then: stdio delegates its destination to the user's proxy.
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "proxied", string(body))
	hosted := NewPool(t.Context(), Config{})
	defer hosted.CloseIdleConnections()
	require.Nil(t, hosted.transport.Proxy)
}

func TestProxiedHTTPTargetOutsideThePrivateDialRuleIsNotDelivered(t *testing.T) {
	// Given: a stdio pool whose proxy would carry plain HTTP to a public
	// address the private-dial rule does not admit.
	pool := NewPool(t.Context(), Config{Stdio: true})
	defer pool.CloseIdleConnections()
	var proxied atomic.Bool
	pool.transport.Proxy = func(*http.Request) (*url.URL, error) {
		proxied.Store(true)
		return url.Parse("http://proxy.invalid:3128")
	}
	daemon, err := pool.Daemon(creds.SandboxAccess{URL: "http://203.0.113.10/toolbox", Token: "sandbox"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/files/upload", nil)
	require.NoError(t, err)
	// When
	_, err = daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})
	// Then: refused before any connection, so it reached nothing.
	require.True(t, proxied.Load())
	var outcome *sandboxtools.OutcomeError
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
	require.Contains(t, outcome.Message, "requires HTTPS")
}

func TestProxiedHTTPHostNameIsNotDelivered(t *testing.T) {
	// Given: a stdio pool whose proxy would carry plain HTTP to a host name
	// that resolves inside the private-dial rule; the proxy would resolve it
	// again, where the dial guard cannot see the address it reaches.
	pool := NewPool(t.Context(), Config{Stdio: true, AllowPrivateDial: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}})
	defer pool.CloseIdleConnections()
	var proxied atomic.Bool
	pool.transport.Proxy = func(*http.Request) (*url.URL, error) {
		proxied.Store(true)
		return url.Parse("http://proxy.invalid:3128")
	}
	daemon, err := pool.Daemon(creds.SandboxAccess{URL: "http://localhost/toolbox", Token: "sandbox"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/files/upload", nil)
	require.NoError(t, err)
	// When
	_, err = daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})
	// Then: refused before any connection, naming the remedies.
	require.True(t, proxied.Load())
	var outcome *sandboxtools.OutcomeError
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
	require.Equal(t, ErrProxiedHTTPName.Error(), outcome.Message)
}
