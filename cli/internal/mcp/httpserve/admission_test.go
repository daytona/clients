// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type waitingBody struct {
	started chan<- struct{}
	finish  <-chan struct{}
	once    sync.Once
}

func (b *waitingBody) Read([]byte) (int, error) {
	b.once.Do(func() { b.started <- struct{}{} })
	<-b.finish
	return 0, io.EOF
}

func (*waitingBody) Close() error { return nil }

func TestPredispatchAdmissionBoundsConcurrentDecoding(t *testing.T) {
	// Given: valid authenticated requests hold every decoding slot.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	started, done := make(chan struct{}, 64), make(chan struct{}, 64)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	for range 64 {
		go func() {
			defer func() { done <- struct{}{} }()
			request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(t.Context())
			request.Body, request.ContentLength = &waitingBody{started: started, finish: finish}, -1
			handler.ServeHTTP(httptest.NewRecorder(), request)
		}()
	}
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for range 64 {
		select {
		case <-started:
		case <-timeout.C:
			t.Fatal("requests did not reach decoding")
		}
	}
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	release()
	for range 64 {
		<-done
	}
	// Then.
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.Equal(t, "1", recorder.Header().Get("Retry-After"))
}

func TestUnknownLengthBodyIsBoundedDuringProtocolDecode(t *testing.T) {
	// Given.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	request.Body = io.NopCloser(bytes.NewReader(bytes.Repeat([]byte(" "), (4<<20)+1)))
	request.ContentLength = -1
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, request)
	// Then.
	require.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
}

func TestHostedOAuthRequiresRelaySecret(t *testing.T) {
	// Given.
	config := testConfig("https://api.example")
	config.OAuth = OAuthConfig{Issuer: "https://auth.example", ClientID: "client", ClientSecret: "fixture", APIResource: "https://api.example"}
	// When.
	_, err := New(t.Context(), config)
	// Then.
	require.ErrorIs(t, err, ErrConfiguration)
	require.ErrorContains(t, err, "DAYTONA_MCP_RELAY_SECRET")
}

func TestOAuthUnauthorizedAdvertisesConfiguredResourceMetadata(t *testing.T) {
	// Given: an OAuth-enabled server.
	config := testConfig("https://api.example")
	config.OAuth = OAuthConfig{Issuer: "https://auth.example", ClientID: "client", ClientSecret: "fixture", APIResource: "https://api.example"}
	config.RelaySecret = strings.Repeat("ab", 32)
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	defer handler.Close()
	request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	request.Header.Del("Authorization")
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, request)
	// Then.
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.Equal(t, `Bearer resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp"`, recorder.Header().Get("WWW-Authenticate"))
}
