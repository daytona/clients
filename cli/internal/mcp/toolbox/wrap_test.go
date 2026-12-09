// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/require"
)

type countingTransport struct {
	next  http.RoundTripper
	calls *atomic.Int32
}

func (t countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.calls.Add(1)
	return t.next.RoundTrip(req)
}

func TestPoolWrapTransportObservesRequestsBehindTheDialGuard(t *testing.T) {
	// Given: a pool whose transport is wrapped for observation.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	var calls atomic.Int32
	wrap := func(next http.RoundTripper) http.RoundTripper { return countingTransport{next: next, calls: &calls} }
	allowed := NewPool(t.Context(), Config{
		AllowPrivateDial: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		WrapTransport:    wrap,
	})
	t.Cleanup(allowed.CloseIdleConnections)
	refused := NewPool(t.Context(), Config{WrapTransport: wrap})
	t.Cleanup(refused.CloseIdleConnections)
	access := creds.SandboxAccess{URL: server.URL + "/toolbox/sbox", Token: "sandbox-only"}
	do := func(pool *Pool) error {
		daemon, err := pool.Daemon(access)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/files", nil)
		require.NoError(t, err)
		resp, err := daemon.Do(t.Context(), req, 64, sandboxtools.DoOptions{})
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	// When: one request is allowed by the private-dial list and one is not.
	require.NoError(t, do(allowed))
	require.Error(t, do(refused))
	// Then: the wrapper saw both, and the guard still refused the loopback dial.
	require.Equal(t, int32(2), calls.Load())
}
