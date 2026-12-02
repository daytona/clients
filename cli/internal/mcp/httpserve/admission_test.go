// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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

// holdBodies starts count requests from each caller whose bodies wait until
// finish closes, and returns once all of them are being received.
func holdBodies(t *testing.T, handler *Handler, callers []string, count int, finish <-chan struct{}, done chan<- struct{}) {
	t.Helper()
	started := make(chan struct{}, len(callers)*count)
	for _, caller := range callers {
		for range count {
			go func() {
				defer func() { done <- struct{}{} }()
				request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(t.Context())
				request.Body, request.ContentLength = &waitingBody{started: started, finish: finish}, -1
				request.RemoteAddr = caller + ":12345"
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}()
		}
	}
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for range len(callers) * count {
		select {
		case <-started:
		case <-timeout.C:
			t.Fatal("requests did not start sending their bodies")
		}
	}
}

func TestSlowBodiesDoNotHoldSharedSlots(t *testing.T) {
	// Given: five callers each send sixteen bodies slowly, more than the 64
	// shared slots.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	done := make(chan struct{}, 80)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	var callers []string
	for i := range 5 {
		callers = append(callers, "192.0.2."+strconv.Itoa(20+i))
	}
	holdBodies(t, handler, callers, receiptsPerCaller, finish, done)
	recorder := httptest.NewRecorder()
	// When: another caller sends a complete request.
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	release()
	for range 80 {
		<-done
	}
	// Then: it is served.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
}

func TestSlowBodiesAreBoundedPerCaller(t *testing.T) {
	// Given: one caller sends sixteen bodies slowly.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	done := make(chan struct{}, receiptsPerCaller)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	holdBodies(t, handler, []string{"198.51.100.7"}, receiptsPerCaller, finish, done)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	flooded := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(ctx)
	flooded.RemoteAddr = "198.51.100.7:23456"
	floodedRecorder, otherRecorder := httptest.NewRecorder(), httptest.NewRecorder()
	// When: the same caller sends one more, which waits for a receipt within
	// its context, and another caller its first.
	handler.ServeHTTP(floodedRecorder, flooded)
	handler.ServeHTTP(otherRecorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	release()
	for range receiptsPerCaller {
		<-done
	}
	// Then: only the slow caller waits.
	require.Equal(t, http.StatusTooManyRequests, floodedRecorder.Code)
	require.Equal(t, "1", floodedRecorder.Header().Get("Retry-After"))
	require.Equal(t, http.StatusOK, otherRecorder.Code)
}

func TestSharedSlotsBoundConcurrentAuthentication(t *testing.T) {
	// Given: 64 requests with new keys wait for the API to check them, from
	// eight callers within each caller's lookup budget.
	lookups, unblock := make(chan struct{}, 64), make(chan struct{})
	defer close(unblock)
	handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer dtn_known" {
			lookups <- struct{}{}
			<-unblock
		}
		keyAPI(w, request)
	}))
	known := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	known.Header.Set("Authorization", "Bearer dtn_known")
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, known) // The key is checked once and remembered.
	require.Equal(t, http.StatusOK, first.Code)
	var wg sync.WaitGroup
	for caller := range 8 {
		for key := range 8 {
			wg.Go(func() {
				request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(t.Context())
				request.RemoteAddr = "203.0.113." + strconv.Itoa(caller+1) + ":12345"
				request.Header.Set("Authorization", "Bearer dtn_new"+strconv.Itoa(caller)+"x"+strconv.Itoa(key))
				handler.ServeHTTP(httptest.NewRecorder(), request)
			})
		}
	}
	for range 64 {
		<-lookups
	}
	// When: a remembered key needs no lookup but a shared slot.
	recorder := httptest.NewRecorder()
	again := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	again.Header.Set("Authorization", "Bearer dtn_known")
	handler.ServeHTTP(recorder, again)
	unblock <- struct{}{}
	// Then.
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.Contains(t, recorder.Body.String(), "server is busy")
	go func() {
		for range 63 {
			unblock <- struct{}{}
		}
	}()
	wg.Wait()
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

func TestReceiptQueueIsBoundedPerCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: one caller holds every receipt and fills the queue.
		var receipts callerReceipts
		caller := netip.MustParseAddr("198.51.100.7")
		for range receiptsPerCaller {
			release, admitted := receipts.acquire(t.Context(), caller)
			require.True(t, admitted)
			defer release()
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		for range receiptQueue {
			go receipts.acquire(ctx, caller)
		}
		synctest.Wait()
		// When: one more request arrives.
		start := time.Now()
		_, admitted := receipts.acquire(t.Context(), caller)
		// Then: it is refused at once, without waiting.
		require.False(t, admitted)
		require.Zero(t, time.Since(start))
		cancel()
		synctest.Wait()
	})
}

func TestReceiptIsNotTakenForACancelledRequest(t *testing.T) {
	// Given: a request cancelled while a receipt is free.
	var receipts callerReceipts
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// When.
	for range 100 {
		_, admitted := receipts.acquire(ctx, netip.MustParseAddr("198.51.100.7"))
		// Then: it is refused, and keeps nothing.
		require.False(t, admitted)
	}
	require.Empty(t, receipts.callers)
}
