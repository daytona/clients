// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// holdDecoding starts count requests for each credential whose bodies wait
// until finish closes, and returns once all of them are decoding.
func holdDecoding(t *testing.T, handler *Handler, credentials []string, count int, finish <-chan struct{}, done chan<- struct{}) {
	t.Helper()
	started := make(chan struct{}, len(credentials)*count)
	for _, credential := range credentials {
		for range count {
			go func() {
				defer func() { done <- struct{}{} }()
				request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(t.Context())
				request.Body, request.ContentLength = &waitingBody{started: started, finish: finish}, -1
				request.Header.Set("Authorization", "Bearer "+credential)
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}()
		}
	}
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for range len(credentials) * count {
		select {
		case <-started:
		case <-timeout.C:
			t.Fatal("requests did not reach decoding")
		}
	}
}

func TestPredispatchAdmissionBoundsConcurrentDecoding(t *testing.T) {
	// Given: eight credentials' valid requests hold every decoding slot.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	done := make(chan struct{}, 64)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	var credentials []string
	for i := range 8 {
		credentials = append(credentials, "dtn_holder"+strconv.Itoa(i))
	}
	holdDecoding(t, handler, credentials, 8, finish, done)
	recorder := httptest.NewRecorder()
	// When: a ninth credential arrives.
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	release()
	for range 64 {
		<-done
	}
	// Then.
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.Equal(t, "1", recorder.Header().Get("Retry-After"))
}

func TestPredispatchAdmissionBoundsOneCredentialsSlowBodies(t *testing.T) {
	// Given: one credential holds eight requests whose bodies arrive slowly.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	done := make(chan struct{}, 8)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	holdDecoding(t, handler, []string{"dtn_slow"}, 8, finish, done)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	flooded := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(ctx)
	flooded.Header.Set("Authorization", "Bearer dtn_slow")
	floodedRecorder, otherRecorder := httptest.NewRecorder(), httptest.NewRecorder()
	// When: the same credential sends a ninth, and another credential its first.
	handler.ServeHTTP(floodedRecorder, flooded)
	handler.ServeHTTP(otherRecorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	release()
	for range 8 {
		<-done
	}
	// Then: only the slow credential waits, and gives up within its context.
	require.Equal(t, http.StatusTooManyRequests, floodedRecorder.Code)
	require.Equal(t, http.StatusOK, otherRecorder.Code)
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
