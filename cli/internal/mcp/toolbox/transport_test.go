// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDaemonRefusesPrivateAddressOverBothTransports(t *testing.T) {
	for _, stdio := range []bool{false, true} {
		t.Run(map[bool]string{false: "http", true: "stdio"}[stdio], func(t *testing.T) {
			// Given: a private proxy without an explicit range or private API.
			var reached atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
			defer server.Close()
			pool := NewPool(t.Context(), Config{Stdio: stdio})
			defer pool.CloseIdleConnections()
			daemon, err := pool.Daemon(creds.SandboxAccess{URL: server.URL, Token: "sandbox-credential-fixture"})
			require.NoError(t, err)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/info", nil)
			require.NoError(t, err)

			// When.
			_, err = daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})

			// Then: the dial guard prevents any request from reaching the host.
			var outcome *sandboxtools.OutcomeError
			require.ErrorAs(t, err, &outcome)
			require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
			require.Contains(t, outcome.Message, ErrPrivateDial.Error())
			require.False(t, reached.Load())
		})
	}
}

func TestDaemonTLSFailureIsNotDelivered(t *testing.T) {
	// Given: a proxy whose certificate is not trusted.
	var reached atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer server.Close()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL, Token: "sandbox"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/processes", nil)
	require.NoError(t, err)

	// When.
	_, err = daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})

	// Then.
	var outcome *sandboxtools.OutcomeError
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
	require.False(t, reached.Load())
}

func TestDaemonDisconnectAfterCreateIsDeliveryUnknown(t *testing.T) {
	// Given: the server receives the create, then drops the response.
	var creates atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, http.MethodPost, req.Method)
		creates.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if !assert.NoError(t, err) {
			return
		}
		assert.NoError(t, conn.Close())
	}))
	defer server.Close()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL, Token: "sandbox"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/processes", nil)
	require.NoError(t, err)

	// When.
	_, err = daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})

	// Then: replay would duplicate a process; the transport reports uncertainty.
	var outcome *sandboxtools.OutcomeError
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, sandboxtools.DeliveryUnknown, outcome.Delivery)
	require.Equal(t, int32(1), creates.Load())
}

func TestDaemonCancellationEndsUpstreamRequest(t *testing.T) {
	// Given: the proxy holds the call until its context ends.
	started, stopped := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		close(started)
		<-req.Context().Done()
		close(stopped)
	}))
	defer server.Close()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL, Token: "sandbox"})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/processes/p/wait", nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := daemon.Do(ctx, req, 1024, sandboxtools.DoOptions{})
		done <- err
	}()
	<-started

	// When.
	cancel()

	// Then: both caller and proxy finish, without waiting for a client-wide timeout.
	require.Error(t, <-done)
	<-stopped
}

func TestDaemonReusesHostConnectionAcrossSandboxCredentials(t *testing.T) {
	// Given: two sandboxes served by one host and one transport pool.
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, "Bearer "+req.URL.Path[1:], req.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "ok")
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	pool := localPool(t)

	// When: successive calls use different credentials on the same host.
	for _, sandbox := range []string{"one", "two"} {
		daemon, err := pool.Daemon(creds.SandboxAccess{URL: server.URL, Token: sandbox})
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/"+sandbox, nil)
		require.NoError(t, err)
		response, err := daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})
		require.NoError(t, err)
		_, err = io.ReadAll(response.Body)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
	}

	// Then: pooling shares connections, never bearers.
	require.Equal(t, int32(1), connections.Load())
}
