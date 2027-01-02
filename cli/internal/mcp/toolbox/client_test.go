// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func localPool(t *testing.T) *Pool {
	t.Helper()
	p := NewPool(t.Context(), Config{Version: "2.1", AllowPrivateDial: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}})
	t.Cleanup(p.CloseIdleConnections)
	return p
}

func TestDaemonScopesPathAndSynthesizesHeaders(t *testing.T) {
	// Given: an organization proxy with a path and an inbound private header.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, "/organization/tools/sbox/files/download", req.URL.Path)
		assert.Equal(t, "/a b", req.URL.Query().Get("path"))
		assert.Equal(t, "Bearer sandbox-only", req.Header.Get("Authorization"))
		assert.Equal(t, "mcp", req.Header.Get("X-Daytona-Source"))
		assert.Equal(t, "2.1", req.Header.Get("X-Daytona-SDK-Version"))
		assert.Equal(t, "daytona-mcp/2.1 (client/1)", req.Header.Get("User-Agent"))
		assert.Empty(t, req.Header.Get("X-Inbound-Secret"))
		_, err := io.WriteString(w, "hello")
		assert.NoError(t, err)
	}))
	defer server.Close()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL + "/organization/tools/sbox", Token: "sandbox-only"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/files/download?path=%2Fa+b", nil)
	require.NoError(t, err)
	req.Header.Set("X-Inbound-Secret", "private")
	// When.
	resp, err := daemon.Do(creds.WithClientIdentity(t.Context(), "client/1"), req, 5, sandboxtools.DoOptions{})
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	// Then.
	require.NoError(t, err)
	require.Equal(t, "hello", string(body))
	require.False(t, daemon.QuietReads())
}

func TestDaemonSendsTheQueryAsOfSending(t *testing.T) {
	// Given: a request built with one wait, and options that give the wait
	// left when it is sent.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, url.Values{"waitMs": {"12000"}, "logs": {"base64"}}, req.URL.Query())
		_, err := io.WriteString(w, "{}")
		assert.NoError(t, err)
	}))
	defer server.Close()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL + "/toolbox/sbox", Token: "sandbox-only"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/processes?waitMs=40000&logs=base64", nil)
	require.NoError(t, err)
	// When.
	resp, err := daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{QueryAtSend: func() url.Values {
		return url.Values{"waitMs": {"12000"}, "logs": {"base64"}}
	}})
	// Then.
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
}

func TestDaemonNeverSendsAnExpiredSandboxToken(t *testing.T) {
	for name, tc := range map[string]struct {
		expires time.Time
		sent    int32
	}{
		"expired": {time.Now().Add(-time.Second), 0},
		"valid":   {time.Now().Add(time.Minute), 1},
	} {
		t.Run(name, func(t *testing.T) {
			// Given.
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				_, err := io.WriteString(w, "{}")
				assert.NoError(t, err)
			}))
			defer server.Close()
			daemon, err := localPool(t).Daemon(creds.SandboxAccess{
				URL: server.URL + "/toolbox/sbox", Token: "sandbox-only", ExpiresAt: tc.expires,
			})
			require.NoError(t, err)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/files", nil)
			require.NoError(t, err)
			// When.
			resp, err := daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})
			// Then: an expired token is refused before it is sent, as a
			// rejected token the caller replaces with a new one.
			require.Equal(t, tc.sent, requests.Load())
			if tc.sent == 1 {
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				return
			}
			var outcome *sandboxtools.OutcomeError
			require.ErrorAs(t, err, &outcome)
			require.Equal(t, http.StatusUnauthorized, outcome.Status)
			require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
		})
	}
}

func TestDaemonNeverWritesATokenThatExpiresWhileConnecting(t *testing.T) {
	// Given: a toolbox that accepts connections but never completes TLS, and a
	// token that expires while the client waits for it.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, acceptErr := listener.Accept(); acceptErr == nil {
			accepted <- conn
		}
	}()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{
		URL: "https://" + listener.Addr().String() + "/toolbox/sbox", Token: "sandbox-only",
		ExpiresAt: time.Now().Add(300 * time.Millisecond),
	})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/files/upload", nil)
	require.NoError(t, err)
	started := time.Now()
	// When.
	_, err = daemon.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})
	elapsed := time.Since(started)
	select {
	case conn := <-accepted:
		require.NoError(t, conn.Close())
	case <-time.After(time.Second):
	}
	// Then: the request ends at the expiry, as a token that was not sent.
	var outcome *sandboxtools.OutcomeError
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, http.StatusUnauthorized, outcome.Status)
	require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
	require.Less(t, elapsed, 5*time.Second)
}

func TestDaemonBodyLimitIsNotSilentEOF(t *testing.T) {
	// Given.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, strings.Repeat("a", 1024)) }))
	defer server.Close()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL, Token: "sandbox"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/files/download", nil)
	require.NoError(t, err)
	// When.
	resp, err := daemon.Do(t.Context(), req, 32, sandboxtools.DoOptions{})
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	// Then.
	require.ErrorIs(t, err, sandboxtools.ErrBodyLimit)
	require.Len(t, body, 32)
}

func TestDaemonDoesNotFollowRedirect(t *testing.T) {
	// Given.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/forbidden")
		w.WriteHeader(302)
	}))
	defer server.Close()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL, Token: "sandbox"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/start", nil)
	require.NoError(t, err)
	// When.
	resp, err := daemon.Do(t.Context(), req, 32, sandboxtools.DoOptions{})
	// Then.
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 302, resp.StatusCode)
}

func TestDaemonClassifiesProxyAndGuestEnvelopes(t *testing.T) {
	tests := []struct {
		name, source, code string
		status             int
		outcome            bool
		delivery           sandboxtools.Delivery
	}{
		{"proxy unauthorized", "DAYTONA_PROXY", "UNAUTHORIZED", 401, true, sandboxtools.NotDelivered},
		{"proxy forbidden", "DAYTONA_PROXY", "FORBIDDEN", 403, true, sandboxtools.NotDelivered},
		{"proxy asleep", "DAYTONA_PROXY", "SANDBOX_NOT_RUNNING", 409, true, sandboxtools.NotDelivered},
		{"proxy wake failed", "DAYTONA_PROXY", "SANDBOX_START_FAILED", 409, true, sandboxtools.NotDelivered},
		{"proxy waking", "DAYTONA_PROXY", "SANDBOX_WAKING", 503, true, sandboxtools.NotDelivered},
		{"proxy missing", "DAYTONA_PROXY", "NOT_FOUND", 404, true, sandboxtools.NotDelivered},
		{"proxy gateway", "DAYTONA_PROXY", "BAD_GATEWAY", 502, true, sandboxtools.DeliveryUnknown},
		{"proxy busy", "DAYTONA_PROXY", "SERVICE_UNAVAILABLE", 503, true, sandboxtools.DeliveryUnknown},
		{"proxy rate limited", "DAYTONA_PROXY", "RATE_LIMITED", 429, true, sandboxtools.NotDelivered},
		{"web acl", "DAYTONA_API", "RATE_LIMITED", 429, true, sandboxtools.NotDelivered},
		{"guest unauthorized", "DAYTONA_DAEMON", "UNAUTHORIZED", 401, false, 0},
		{"guest route", "DAYTONA_DAEMON", "NOT_FOUND", 404, false, 0},
		{"unknown source", "guest", "SANDBOX_NOT_RUNNING", 409, false, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Given.
			body := `{"source":"` + test.source + `","code":"` + test.code + `","message":"answer"}`
			resp := &http.Response{
				StatusCode: test.status, Body: io.NopCloser(strings.NewReader(body)),
				Header: http.Header{"Content-Type": []string{"application/json"}},
			}
			// When.
			got, err := classify(t.Context(), resp, 1024)
			// Then.
			if test.outcome {
				var outcome *sandboxtools.OutcomeError
				require.ErrorAs(t, err, &outcome)
				require.Equal(t, test.delivery, outcome.Delivery)
				return
			}
			require.NoError(t, err)
			defer got.Body.Close()
			data, err := io.ReadAll(got.Body)
			require.NoError(t, err)
			require.Equal(t, body, string(data))
		})
	}
}
