// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

// mintServer answers sandbox access token mints with tokens tok-1, tok-2, …
// expiring after lifetime, and records each mint body.
type mintServer struct {
	*httptest.Server
	mu       sync.Mutex
	bodies   []map[string]any
	lifetime time.Duration
	status   int
}

func newMintServer(t *testing.T, lifetime time.Duration) *mintServer {
	s := &mintServer{lifetime: lifetime, status: http.StatusCreated}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/sandboxes/sbx/access-token" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.Header.Get("Authorization") != "Bearer api-key" {
			t.Errorf("mint authorized with %q", r.Header.Get("Authorization"))
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		n := len(s.bodies)
		status := s.status
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusCreated {
			_, _ = io.WriteString(w, `{"code":"FORBIDDEN","message":"not permitted"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":"tok-%d","token_type":"Bearer","expires_at":%q,"operations":["toolbox:exec"]}`, n, time.Now().Add(s.lifetime).UTC().Format(time.RFC3339Nano))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *mintServer) mints() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

func TestMintAccessToken_sendsOnlyTheFieldsGiven(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request AccessTokenRequest
		want    map[string]any
	}{
		{"everything left to the server", AccessTokenRequest{}, map[string]any{}},
		{"no operations and no ports", AccessTokenRequest{Operations: []string{}, Ports: []int32{}}, map[string]any{"operations": []any{}, "ports": []any{}}},
		{"a TTL rounded up to whole seconds", AccessTokenRequest{Operations: []string{OperationFS}, TTL: 1500 * time.Millisecond}, map[string]any{"operations": []any{"toolbox:fs"}, "ttl_seconds": float64(2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newMintServer(t, time.Minute)
			token, err := MintAccessToken(t.Context(), api.New(server.URL, "api-key", "test"), "sbx", tc.request)
			require.NoError(t, err)
			require.Equal(t, "tok-1", token.Token)
			require.False(t, token.ExpiresAt.IsZero())
			require.Equal(t, []map[string]any{tc.want}, server.bodies)
		})
	}
}

func TestMintAccessToken_refusesATokenThatCannotBeSentAsABearer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"access_token":"s3cr3t\n","token_type":"Bearer","expires_at":"2099-01-01T00:00:00Z","operations":[]}`)
	}))
	defer server.Close()
	_, err := MintAccessToken(t.Context(), api.New(server.URL, "api-key", "test"), "sbx", AccessTokenRequest{})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "s3cr3t")
}

func TestSandboxCredential_reusesTheTokenUntilItsRefreshTime(t *testing.T) {
	// Given a credential over a mint that grants the requested five minutes.
	server := newMintServer(t, 5*time.Minute)
	credential := NewSandboxCredential(api.New(server.URL, "api-key", "test"), "sbx", []string{OperationExec})
	now := time.Now()
	credential.now = func() time.Time { return now }

	// When asking for a bearer several times within its lifetime.
	first, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	second, err := credential.Bearer(t.Context())
	require.NoError(t, err)

	// Then one token is minted, limited to the operations and no ports.
	require.Equal(t, "tok-1", first)
	require.Equal(t, first, second)
	require.Equal(t, []map[string]any{{"operations": []any{"toolbox:exec"}, "ports": []any{}, "ttl_seconds": float64(300)}}, server.bodies)

	// When the clock is just short of a minute before its expiry.
	now = now.Add(3*time.Minute + 59*time.Second)
	still, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	require.Equal(t, first, still)

	// When the clock passes a minute before its expiry.
	now = now.Add(2 * time.Second)
	third, err := credential.Bearer(t.Context())

	// Then a new token is minted.
	require.NoError(t, err)
	require.Equal(t, "tok-2", third)
}

func TestSandboxCredential_refreshesHalfwayThroughAShortLifetime(t *testing.T) {
	server := newMintServer(t, time.Minute)
	credential := NewSandboxCredential(api.New(server.URL, "api-key", "test"), "sbx", nil)
	now := time.Now()
	credential.now = func() time.Time { return now }
	_, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	now = now.Add(20 * time.Second)
	_, err = credential.Bearer(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, server.mints())
	now = now.Add(15 * time.Second)
	token, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	require.Equal(t, "tok-2", token)
}

func TestSandboxCredential_countsTheRequestedLifetime_whenTheLocalClockRunsAhead(t *testing.T) {
	// Given a local clock ten minutes ahead of the API's, so every expires_at
	// looks past.
	server := newMintServer(t, 5*time.Minute)
	credential := NewSandboxCredential(api.New(server.URL, "api-key", "test"), "sbx", nil)
	now := time.Now().Add(10 * time.Minute)
	credential.now = func() time.Time { return now }
	// When asking for bearers within the requested lifetime.
	first, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	now = now.Add(3 * time.Minute)
	second, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	// Then one token serves them, instead of a mint per request.
	require.Equal(t, "tok-1", first)
	require.Equal(t, first, second)
	// And it is replaced a minute before the requested lifetime ends.
	now = now.Add(time.Minute + time.Second)
	third, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	require.Equal(t, "tok-2", third)
}

func TestSandboxCredential_holdsATokenNoLongerThanTheRequestedLifetime_whenTheLocalClockRunsBehind(t *testing.T) {
	// Given a local clock ten minutes behind the API's, so expires_at looks
	// fifteen minutes away.
	server := newMintServer(t, 5*time.Minute)
	credential := NewSandboxCredential(api.New(server.URL, "api-key", "test"), "sbx", nil)
	now := time.Now().Add(-10 * time.Minute)
	credential.now = func() time.Time { return now }
	first, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	// When asking again just before the requested lifetime's refresh time.
	now = now.Add(3*time.Minute + 59*time.Second)
	second, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	require.Equal(t, first, second)
	// Then the token is replaced a minute before the requested lifetime
	// ends, not a minute before the expires_at the skewed clock reads.
	now = now.Add(2 * time.Second)
	third, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"tok-1", "tok-2"}, []string{first, third})
}

func TestSandboxCredential_refusesAMintResponseWithoutExpiresAt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"access_token":"tok","token_type":"Bearer","operations":[]}`)
	}))
	defer server.Close()
	credential := NewSandboxCredential(api.New(server.URL, "api-key", "test"), "sbx", nil)
	_, err := credential.Bearer(t.Context())
	require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
	require.Contains(t, err.Error(), "no expires_at")
}

func TestSandboxCredential_waiterGivesUpWithItsOwnContext_whileAnotherRequestMints(t *testing.T) {
	// Given a mint that does not answer until released.
	release := make(chan struct{})
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"access_token":"tok","token_type":"Bearer","expires_at":%q,"operations":[]}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	defer server.Close()
	defer close(release)
	credential := NewSandboxCredential(api.New(server.URL, "api-key", "test"), "sbx", nil)
	minted := make(chan error, 1)
	go func() {
		_, err := credential.Bearer(context.Background())
		minted <- err
	}()
	<-started
	// When a second request waits for that mint with a context that ends.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	waitStarted := time.Now()
	_, err := credential.Bearer(ctx)
	// Then it returns its own timeout promptly, without waiting for the mint.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.Less(t, time.Since(waitStarted), 2*time.Second)
	release <- struct{}{}
	require.NoError(t, <-minted)
}

func TestSandboxCredential_rejectedDropsOnlyTheCurrentToken(t *testing.T) {
	server := newMintServer(t, 10*time.Minute)
	credential := NewSandboxCredential(api.New(server.URL, "api-key", "test"), "sbx", nil)
	first, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	credential.Rejected("some-older-token")
	same, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	require.Equal(t, first, same)
	credential.Rejected(first)
	next, err := credential.Bearer(t.Context())
	require.NoError(t, err)
	require.Equal(t, "tok-2", next)
}

func TestSandboxCredential_returnsTheMintError(t *testing.T) {
	server := newMintServer(t, time.Minute)
	server.status = http.StatusForbidden
	credential := NewSandboxCredential(api.New(server.URL, "api-key", "test"), "sbx", nil)
	_, err := credential.Bearer(t.Context())
	require.Equal(t, cerr.ExitForbidden, cerr.ExitCode(err))
}

func TestSandboxCredential_remintsWithAnExchangedAPICredential_eachTimeItIsRejected(t *testing.T) {
	// Given an API that accepts only the latest exchanged credential.
	current := "api-key-1"
	exchanges := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+current {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED","message":"expired"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"access_token":"tok","token_type":"Bearer","expires_at":%q,"operations":[]}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	defer server.Close()
	apiClient := api.New(server.URL, current, "test")
	var rejected []string
	apiClient.OnUnauthorized = func(_ context.Context, refused string) (string, error) {
		exchanges++
		rejected = append(rejected, refused)
		return current, nil
	}
	credential := NewSandboxCredential(apiClient, "sbx", nil)
	for round := 2; round <= 3; round++ {
		// When the API credential expires and the token needs a new mint.
		current = fmt.Sprintf("api-key-%d", round)
		credential.Rejected("tok")
		_, err := credential.Bearer(t.Context())
		// Then the mint exchanges the API credential and succeeds, every time.
		require.NoError(t, err, "round %d", round)
	}
	require.Equal(t, 2, exchanges)
	// Each exchange was told the credential refused that time, not the first.
	require.Equal(t, []string{"api-key-1", "api-key-2"}, rejected)
}

func TestClientWithSandboxCredential_neverSendsTheAPICredentialToTheToolbox(t *testing.T) {
	mint := newMintServer(t, 10*time.Minute)
	var seen []string
	toolbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ports":[3000]}`)
	}))
	defer toolbox.Close()
	apiClient := api.New(mint.URL, "api-key", "test")
	client := NewWithSandboxCredential(apiClient.WithBaseURL(toolbox.URL), NewSandboxCredential(apiClient, "sbx", nil))
	_, err := client.ListPorts(t.Context())
	require.NoError(t, err)
	_, err = client.ListPorts(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"Bearer tok-1", "Bearer tok-1"}, seen)
	for _, header := range seen {
		require.False(t, strings.Contains(header, "api-key"))
	}
}

func TestClientWithSandboxCredential_succeedsWithANewToken_whenTheToolboxRefusesTheFirst(t *testing.T) {
	// Given a toolbox that refuses the first token it sees.
	mint := newMintServer(t, 10*time.Minute)
	var seen []string
	toolbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if len(seen) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED","message":"unauthorized"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ports":[3000]}`)
	}))
	defer toolbox.Close()
	apiClient := api.New(mint.URL, "api-key", "test")
	client := NewWithSandboxCredential(apiClient.WithBaseURL(toolbox.URL), NewSandboxCredential(apiClient, "sbx", nil))
	// When making one request.
	ports, err := client.ListPorts(t.Context())
	// Then it succeeds with the second token.
	require.NoError(t, err)
	require.Equal(t, []int32{3000}, ports)
	require.Equal(t, []string{"Bearer tok-1", "Bearer tok-2"}, seen)
}

func TestClientWithSandboxCredential_retriesTheAttachHandshakeOnce_withANewToken(t *testing.T) {
	for _, tc := range []struct {
		name      string
		refusals  int
		wantError bool
	}{
		{"a refused token is replaced", 1, false},
		{"a refused replacement stands", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mint := newMintServer(t, 10*time.Minute)
			var seen []string
			toolbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Empty(t, r.URL.RawQuery, "the attach URL carries no credential")
				seen = append(seen, r.Header.Get("Authorization"))
				if len(seen) <= tc.refusals {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED","message":"unauthorized"}`)
					return
				}
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack: %v", err)
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", expectedWebSocketAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()
			}))
			defer toolbox.Close()
			apiClient := api.New(mint.URL, "api-key", "test")
			client := NewWithSandboxCredential(apiClient.WithBaseURL(toolbox.URL), NewSandboxCredential(apiClient, "sbx", nil))
			ws, err := client.AttachWebSocket(t.Context(), "proc", "")
			if ws != nil {
				_ = ws.conn.Close()
			}
			require.Equal(t, tc.wantError, err != nil, "%v", err)
			require.Equal(t, []string{"Bearer tok-1", "Bearer tok-2"}, seen)
			if tc.wantError {
				require.Equal(t, cerr.ExitAuth, cerr.ExitCode(err))
			}
		})
	}
}

func TestClientWithSandboxCredential_dropsARefusedTokenWithoutReplayingAStreamedBody(t *testing.T) {
	mint := newMintServer(t, 10*time.Minute)
	requests := 0
	toolbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED","message":"unauthorized"}`)
	}))
	defer toolbox.Close()
	apiClient := api.New(mint.URL, "api-key", "test")
	client := NewWithSandboxCredential(apiClient.WithBaseURL(toolbox.URL), NewSandboxCredential(apiClient, "sbx", nil))
	reader, writer := io.Pipe()
	go func() { _, _ = io.WriteString(writer, "data"); _ = writer.Close() }()
	_, err := client.Stream(t.Context(), http.MethodPost, "/files/upload", nil, reader, "application/octet-stream")
	require.Equal(t, cerr.ExitAuth, cerr.ExitCode(err))
	require.Equal(t, 1, requests)
	require.Equal(t, 1, mint.mints())
	// The refused token is still dropped: the next request mints a new one.
	_, _ = client.ListPorts(t.Context())
	require.Equal(t, 3, requests)
	require.Equal(t, 3, mint.mints())
}
