// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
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
			notices := make(chan string, 4)
			lb.Notice = func(line string) { notices <- line }
			c := rawStart(t, lb)
			if reset {
				require.NoError(t, c.SetLinger(0))
			}
			require.NoError(t, c.Close())
			time.Sleep(50 * time.Millisecond)
			close(gone)
			newPeerOwner = prev

			// Then the login is not bound to it, the terminal says why, and
			// the user's browser still completes it.
			requireNeverStarted(t, lb)
			select {
			case line := <-notices:
				require.Contains(t, line, "ignored a sign-in link request whose connection was already closed")
			case <-time.After(5 * time.Second):
				t.Fatal("no notice for the dropped start request")
			}
			requireRealBrowserCompletes(t, lb)
		})
	}
}

func TestLoopbackStartWhoseClientResetsAfterTheResponseDoesNotBindTheLogin(t *testing.T) {
	// Given a client whose connection is reset right after the start
	// response is written.
	resets := make(chan *net.TCPConn, 1)
	done := make(chan struct{})
	var once sync.Once
	prev := afterStartWrite
	afterStartWrite = func() {
		once.Do(func() {
			// Only the first start request (this client's) is reset; the
			// user's browser that follows is not.
			c := <-resets
			_ = c.SetLinger(0)
			_ = c.Close()
			time.Sleep(50 * time.Millisecond)
			close(done)
		})
	}
	t.Cleanup(func() { afterStartWrite = prev })
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()

	// When it sends the start request.
	resets <- rawStart(t, lb)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the start request was not handled")
	}
	requireNeverStarted(t, lb)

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

// requireNeverStarted checks that the login stays unbound for a while.
func requireNeverStarted(t *testing.T, lb *Loopback) {
	t.Helper()
	require.Never(t, func() bool {
		lb.mu.Lock()
		defer lb.mu.Unlock()
		return lb.started
	}, 300*time.Millisecond, 10*time.Millisecond)
}

// pauseAfterStartWrite holds every start request between writing its
// response and deciding whether it bound the login, until the returned
// release is called; paused receives once a request is held.
func pauseAfterStartWrite(t *testing.T) (paused <-chan struct{}, release func()) {
	t.Helper()
	held, resume := make(chan struct{}, 1), make(chan struct{})
	prev := afterStartWrite
	afterStartWrite = func() {
		held <- struct{}{}
		<-resume
	}
	var once sync.Once
	release = func() { once.Do(func() { close(resume) }) }
	t.Cleanup(func() { release(); afterStartWrite = prev })
	return held, release
}

// startCookie reads the start response's headers from c and returns its
// binding cookie as a Cookie header value.
func startCookie(t *testing.T, c net.Conn, lb *Loopback) string {
	t.Helper()
	require.NoError(t, c.SetReadDeadline(time.Now().Add(5*time.Second)))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusFound, resp.StatusCode)
	for _, ck := range resp.Cookies() {
		if ck.Name == lb.cookie {
			return ck.Name + "=" + ck.Value
		}
	}
	t.Fatal("the start response set no binding cookie")
	return ""
}

// rawCallback sends the callback with cookie and returns its status. It
// makes no assertions, so it may run off the test goroutine.
func rawCallback(browser *http.Client, lb *Loopback, cookie string) (int, error) {
	req, err := http.NewRequest(http.MethodGet, lb.RedirectURI()+"?code=c1&state=expected", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Cookie", cookie)
	resp, err := browser.Do(req)
	if err != nil {
		return 0, err
	}
	return resp.StatusCode, resp.Body.Close()
}

type callbackResult struct {
	status int
	err    error
}

func TestLoopbackWaitsForTheStartDecisionBeforeCheckingACallback(t *testing.T) {
	// Given a browser that got the start response's headers, while the
	// start request has not yet recorded that it bound the login.
	paused, release := pauseAfterStartWrite(t)
	checked := make(chan struct{}, 2)
	prev := newPeerOwner
	newPeerOwner = func() peerOwner {
		return func(string, int) (int, peerStatus) {
			checked <- struct{}{}
			return os.Getuid(), peerListed
		}
	}
	t.Cleanup(func() { newPeerOwner = prev })
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	c := rawStart(t, lb)
	defer func() { _ = c.Close() }()
	<-checked
	<-paused
	cookie := startCookie(t, c, lb)

	// When it calls back at once (the provider redirected straight back),
	// and the callback has passed its owner check while the start is paused.
	status := make(chan callbackResult, 1)
	browser := newBrowser(t)
	go func() {
		code, err := rawCallback(browser, lb, cookie)
		status <- callbackResult{code, err}
	}()
	<-checked
	time.Sleep(20 * time.Millisecond)
	release()

	// Then the callback is accepted and the login completes.
	var got callbackResult
	select {
	case got = <-status:
	case <-time.After(10 * time.Second):
		t.Fatal("the callback did not complete")
	}
	require.NoError(t, got.err)
	require.Equal(t, http.StatusOK, got.status)
	res, err := lb.Wait(t.Context(), 5*time.Second)
	require.NoError(t, err)
	require.Equal(t, "c1", res.Code)
}

func TestLoopbackCookieOfAnAttemptThatDidNotBindIsRefused(t *testing.T) {
	// Given a client that read the start response's cookie and then reset
	// the connection, so its attempt did not bind the login.
	paused, release := pauseAfterStartWrite(t)
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	c := rawStart(t, lb)
	<-paused
	stale := startCookie(t, c, lb)
	require.NoError(t, c.SetLinger(0))
	require.NoError(t, c.Close())
	time.Sleep(50 * time.Millisecond)
	release()
	requireNeverStarted(t, lb)

	// When the user's browser then binds the login, and a callback with the
	// earlier attempt's cookie arrives.
	startedBrowser(t, lb)
	status, err := rawCallback(newBrowser(t), lb, stale)
	require.NoError(t, err)

	// Then that callback is refused: each attempt has its own cookie.
	require.Equal(t, http.StatusBadRequest, status)
	_, err = lb.Wait(t.Context(), 50*time.Millisecond)
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
}

// failingRawConn is a syscall.Conn whose socket cannot be reached.
type failingRawConn struct{ net.Conn }

func (failingRawConn) SyscallConn() (syscall.RawConn, error) {
	return nil, errors.New("no raw connection")
}

func TestConnClosedTreatsAnUnreadableStateAsNotGone(t *testing.T) {
	// Given connections whose TCP state cannot be read: one already closed
	// (its descriptor is gone), and one without a raw connection.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	closed, err := net.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	noRaw := failingRawConn{Conn: closed}

	// Then neither is taken as gone, before or after the response: the
	// cookie binding still protects the callback.
	for _, c := range []net.Conn{closed, noRaw} {
		require.False(t, connClosed(c, false))
		require.False(t, connClosed(c, true))
	}
}
