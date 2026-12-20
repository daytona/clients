// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// rawStart sends a start request on a plain TCP connection and returns it.
func rawStart(t *testing.T, lb *Loopback) *net.TCPConn {
	t.Helper()
	start := lb.StartURL(fixtureAuthorizeURL)
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", lb.port()))
	require.NoError(t, err)
	path := start[len(fmt.Sprintf("http://127.0.0.1:%d", lb.port())):]
	_, err = fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", path, lb.port())
	require.NoError(t, err)
	return c.(*net.TCPConn)
}

// requireRealBrowserCompletes checks that the login is not started: the
// user's browser still opens the link as the first browser and completes.
func requireRealBrowserCompletes(t *testing.T, lb *Loopback) {
	t.Helper()
	browser := startedBrowser(t, lb)
	resp, err := browser.Get(lb.RedirectURI() + "?code=c1&state=expected")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	res, err := lb.Wait(t.Context(), 5*time.Second)
	require.NoError(t, err)
	require.Equal(t, "c1", res.Code)
	require.Empty(t, res.Err)
	require.NoError(t, lb.Conflict())
}

func TestLoopbackStartFromAGoneClientDoesNotBindTheLogin(t *testing.T) {
	for _, reset := range []bool{true, false} {
		t.Run(map[bool]string{true: "reset", false: "closed"}[reset], func(t *testing.T) {
			// Given a client that sends the start request and is gone (reset
			// or closed) before the request is checked; its socket is no
			// longer listed.
			gone := make(chan struct{})
			prev := newPeerOwner
			newPeerOwner = func() peerOwner {
				return func(string, int) (int, peerStatus) { <-gone; return 0, peerNotListed }
			}
			t.Cleanup(func() { newPeerOwner = prev })
			lb, err := ListenLoopback("expected")
			require.NoError(t, err)
			defer lb.Close()
			c := rawStart(t, lb)
			if reset {
				require.NoError(t, c.SetLinger(0))
			}
			require.NoError(t, c.Close())
			time.Sleep(50 * time.Millisecond)
			close(gone)
			newPeerOwner = prev

			// Then the login is not bound to it.
			time.Sleep(50 * time.Millisecond)
			lb.mu.Lock()
			started := lb.started
			lb.mu.Unlock()
			require.False(t, started)
			requireRealBrowserCompletes(t, lb)
		})
	}
}

func TestLoopbackStartWhoseClientResetsAfterTheResponseDoesNotBindTheLogin(t *testing.T) {
	// Given a client whose connection is reset right after the start
	// response is written.
	resets := make(chan *net.TCPConn, 1)
	prev := afterStartWrite
	afterStartWrite = func() {
		select {
		case c := <-resets:
			_ = c.SetLinger(0)
			_ = c.Close()
			time.Sleep(50 * time.Millisecond)
		default:
		}
	}
	t.Cleanup(func() { afterStartWrite = prev })
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()

	// When it sends the start request.
	c := rawStart(t, lb)
	resets <- c
	require.Eventually(t, func() bool { return len(resets) == 0 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)

	// Then the login is not bound to it, and the user's browser completes.
	requireRealBrowserCompletes(t, lb)
}

func TestLoopbackAbandonedQueuedStartDoesNotFailTheLogin(t *testing.T) {
	// Given every connection slot is held, and a start request is queued
	// behind them and then abandoned by its client (a browser that gave up).
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	addr := fmt.Sprintf("127.0.0.1:%d", lb.port())
	var holders []net.Conn
	for range loopbackMaxConnections {
		h, err := net.Dial("tcp", addr)
		require.NoError(t, err)
		holders = append(holders, h)
	}
	limiter, ok := lb.ln.(*limitListener)
	require.True(t, ok)
	require.Eventually(t, func() bool { return len(limiter.slots) == loopbackMaxConnections }, 5*time.Second, 10*time.Millisecond)
	queued := rawStart(t, lb)
	require.NoError(t, queued.Close())

	// When the slots free up and the queued request is served.
	for _, h := range holders {
		require.NoError(t, h.Close())
	}
	// (an idle listener holds one slot for its next Accept)
	require.Eventually(t, func() bool { return len(limiter.slots) <= 1 }, 5*time.Second, 10*time.Millisecond)

	// Then the login was not bound to it, and the user's browser completes.
	requireRealBrowserCompletes(t, lb)
}
