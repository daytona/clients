// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

const fixtureAuthorizeURL = "https://idp.example.test/authorize?state=expected"

// newBrowser is an HTTP client with its own cookies that, like a browser
// tab, stops at a redirect so the test can follow it by hand.
func newBrowser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &http.Client{Jar: jar, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// startedBrowser is the browser the CLI opened: it has loaded the start URL,
// which redirected it to the authorization URL.
func startedBrowser(t *testing.T, lb *Loopback) *http.Client {
	t.Helper()
	browser := newBrowser(t)
	resp, err := browser.Get(lb.StartURL(fixtureAuthorizeURL))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusFound, resp.StatusCode)
	require.Equal(t, fixtureAuthorizeURL, resp.Header.Get("Location"))
	return browser
}

func TestLoopbackStartURLCarriesNoAuthorizationParameters(t *testing.T) {
	// Given a listener and the authorization URL of a login.
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()

	// When the CLI asks for the URL to open.
	start := lb.StartURL(fixtureAuthorizeURL)

	// Then it is a loopback URL with neither the state nor the challenge.
	u, err := url.Parse(start)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", u.Hostname())
	require.Empty(t, u.RawQuery)
	require.NotContains(t, start, "expected")
	require.NotContains(t, start, "idp.example.test")
}

func TestLoopbackRefusesACallbackFromAnotherBrowser(t *testing.T) {
	// Given the browser the CLI opened has started the login.
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	var notices []string
	lb.Notice = func(line string) { notices = append(notices, line) }
	browser := startedBrowser(t, lb)

	// When another client sends a callback with every value a process
	// command line shows (the redirect URI and the state) and its own code.
	other, err := newBrowser(t).Get(lb.RedirectURI() + "?code=other-account-code&state=expected")
	require.NoError(t, err)
	require.NoError(t, other.Body.Close())

	// Then it is refused, the login keeps waiting, and the CLI's own browser
	// still completes it.
	require.Equal(t, http.StatusBadRequest, other.StatusCode)
	require.Len(t, notices, 1)
	require.Contains(t, notices[0], "did not start this login")
	go func() {
		if resp, err := browser.Get(lb.RedirectURI() + "?code=c1&state=expected"); err == nil {
			_ = resp.Body.Close()
		}
	}()
	res, err := lb.Wait(t.Context(), 5*time.Second)
	require.NoError(t, err)
	require.Equal(t, "c1", res.Code)
	require.Empty(t, res.Err)
}

func TestLoopbackFailsWhenTheStartURLIsOpenedByASecondBrowser(t *testing.T) {
	// Given another client loaded the start URL before the user's browser.
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	first := startedBrowser(t, lb)

	// When the user's browser loads it too.
	second, err := newBrowser(t).Get(lb.StartURL(fixtureAuthorizeURL))
	require.NoError(t, err)
	require.NoError(t, second.Body.Close())

	// Then the login fails visibly, and a callback of the first client that
	// arrives afterwards does not complete it.
	require.Equal(t, http.StatusConflict, second.StatusCode)
	if resp, err := first.Get(lb.RedirectURI() + "?code=c1&state=expected"); err == nil {
		_ = resp.Body.Close()
	}
	res, err := lb.Wait(t.Context(), 5*time.Second)
	require.NoError(t, err)
	require.Empty(t, res.Code)
	require.Contains(t, res.Err, "another browser")
}

func TestLoopbackRefusesAnUnknownStartPath(t *testing.T) {
	// Given a listener.
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	lb.StartURL(fixtureAuthorizeURL)

	// When a client guesses a start path.
	resp, err := newBrowser(t).Get(fmt.Sprintf("http://127.0.0.1:%d/start/guess", lb.port()))

	// Then it gets nothing, and the real start URL still works.
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	startedBrowser(t, lb)
	_, err = lb.Wait(t.Context(), 10*time.Millisecond)
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
}

func TestLoopbackRefusesRequestsFromAnotherLocalUser(t *testing.T) {
	// Given every request comes from a socket another local user owns.
	withPeer(t, otherUID(), peerListed)
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	browser := newBrowser(t)

	// When it loads the start URL and sends a callback.
	start, err := browser.Get(lb.StartURL(fixtureAuthorizeURL))
	require.NoError(t, err)
	require.NoError(t, start.Body.Close())
	callback, err := browser.Get(lb.RedirectURI() + "?code=c1&state=expected")
	require.NoError(t, err)
	require.NoError(t, callback.Body.Close())

	// Then both are refused and the login is still waiting.
	require.Equal(t, http.StatusForbidden, start.StatusCode)
	require.Equal(t, http.StatusForbidden, callback.StatusCode)
	_, err = lb.Wait(t.Context(), 10*time.Millisecond)
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
}

func TestLoopbackAcceptsRequestsRelayedByRoot(t *testing.T) {
	// Given requests arrive through a loopback relay that root owns.
	withPeer(t, 0, peerListed)
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()

	// When the browser starts and completes the login.
	browser := startedBrowser(t, lb)
	resp, err := browser.Get(lb.RedirectURI() + "?code=c1&state=expected")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	// Then the login completes.
	res, err := lb.Wait(t.Context(), 5*time.Second)
	require.NoError(t, err)
	require.Equal(t, "c1", res.Code)
}

// otherUID is a user id that is neither this process's user nor root.
func otherUID() int {
	if os.Getuid() == 4242 {
		return 4243
	}
	return 4242
}

// withPeer makes the socket-owner lookup of listeners started afterwards
// find uid with status for every request.
func withPeer(t *testing.T, uid int, status peerStatus) {
	t.Helper()
	prev := newPeerOwner
	newPeerOwner = func() peerOwner { return func(string, int) (int, peerStatus) { return uid, status } }
	t.Cleanup(func() { newPeerOwner = prev })
}

func TestLoopbackDecidesOnPeerStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		uid    int
		status peerStatus
		want   int
	}{
		{"no lookup on this host", 0, peerUnsupported, http.StatusFound},
		{"owner not listed", 0, peerNotListed, http.StatusFound},
		{"listed as this user", os.Getuid(), peerListed, http.StatusFound},
		{"listed as another user", otherUID(), peerListed, http.StatusForbidden},
		{"tables unreadable", 0, peerUnreadable, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withPeer(t, tc.uid, tc.status)
			lb, err := ListenLoopback("expected")
			require.NoError(t, err)
			defer lb.Close()
			require.Equal(t, tc.want, startStatus(t, lb))
		})
	}
}

func TestLoopbackLimitsOpenConnections(t *testing.T) {
	// Given a listener, and more idle connections to it than its limit.
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	addr := fmt.Sprintf("127.0.0.1:%d", lb.port())
	for range loopbackMaxConnections + 4 {
		c, err := net.Dial("tcp", addr)
		require.NoError(t, err)
		defer func() { _ = c.Close() }()
	}

	// Then at most the limit of them are accepted.
	limiter, ok := lb.ln.(*limitListener)
	require.True(t, ok)
	require.Eventually(t, func() bool { return len(limiter.slots) == loopbackMaxConnections }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, loopbackMaxConnections, len(limiter.slots))
}

func startStatus(t *testing.T, lb *Loopback) int {
	t.Helper()
	resp, err := newBrowser(t).Get(lb.StartURL(fixtureAuthorizeURL))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}

func TestLoopbackAcceptsTheSudoUserWhenRunningAsRoot(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs the CLI to run as root")
	}
	// Given the CLI runs through sudo, and the browser as the user who ran it.
	t.Setenv("SUDO_UID", "4242")
	for uid, want := range map[int]int{4242: http.StatusFound, 4243: http.StatusForbidden} {
		t.Run(strconv.Itoa(uid), func(t *testing.T) {
			withPeer(t, uid, peerListed)
			lb, err := ListenLoopback("expected")
			require.NoError(t, err)
			defer lb.Close()

			// Then that user's browser can start the login, and another user's cannot.
			require.Equal(t, want, startStatus(t, lb))
		})
	}
}

func TestAcceptedPeerTrustsTheSudoUserOnlyForARootCLI(t *testing.T) {
	// Given SUDO_UID names a user.
	t.Setenv("SUDO_UID", strconv.Itoa(otherUID()))

	// Then that user is accepted only when this process runs as root.
	require.Equal(t, os.Getuid() == 0, acceptedPeer(otherUID()))
	require.True(t, acceptedPeer(0))
	require.True(t, acceptedPeer(os.Getuid()))
}

func TestLoopbackLoginFailsWhenASecondBrowserOpensTheLinkAfterTheCallback(t *testing.T) {
	// Given the first browser opened the link and completed the sign-in.
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	first := startedBrowser(t, lb)
	resp, err := first.Get(lb.RedirectURI() + "?code=c1&state=expected")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	res, err := lb.Wait(t.Context(), 5*time.Second)
	require.NoError(t, err)
	require.Equal(t, "c1", res.Code)
	require.NoError(t, lb.Conflict())

	// When another browser opens the link before the CLI saved the tokens.
	second := startStatus(t, lb)

	// Then that browser is told, and the login reports the conflict.
	require.Equal(t, http.StatusConflict, second)
	lb.Close()
	err = lb.Conflict()
	require.Error(t, err)
	require.Equal(t, cerr.ExitAuth, cerr.ExitCode(err))
}

func TestLoopbackRepeatsANoticeAtMostOncePerInterval(t *testing.T) {
	// Given requests another local user keeps sending, and a short interval.
	prev := noticeEvery
	noticeEvery = 200 * time.Millisecond
	t.Cleanup(func() { noticeEvery = prev })
	withPeer(t, otherUID(), peerListed)
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	var mu sync.Mutex
	var notices []string
	lb.Notice = func(line string) { mu.Lock(); notices = append(notices, line); mu.Unlock() }
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(notices) }

	// When several are refused in a row, then again after the interval.
	for range 5 {
		require.Equal(t, http.StatusForbidden, startStatus(t, lb))
	}
	burst := count()
	time.Sleep(noticeEvery + 50*time.Millisecond)
	require.Equal(t, http.StatusForbidden, startStatus(t, lb))

	// Then the terminal gets one notice per burst.
	require.Equal(t, 1, burst)
	require.Equal(t, 2, count())
}

func TestLoopbackThrottlesNoticesWhateverTheRequestCarries(t *testing.T) {
	// Given callbacks with a wrong state, each with other provider text.
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	var notices []string
	lb.Notice = func(line string) { notices = append(notices, line) }

	// When several arrive.
	for i := range 5 {
		resp, err := newBrowser(t).Get(fmt.Sprintf("%s?state=wrong&error=e&error_description=text-%d", lb.RedirectURI(), i))
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}

	// Then the terminal gets one notice.
	require.Len(t, notices, 1)
}

func TestLoopbackRefusesAnEmptyCookieBeforeAnyStart(t *testing.T) {
	// Given a listener whose link no browser has opened yet.
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()
	lb.StartURL(fixtureAuthorizeURL)

	// When a callback carries the binding cookie with an empty value.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, lb.RedirectURI()+"?code=c1&state=expected", nil)
	require.NoError(t, err)
	req.Header.Set("Cookie", lb.cookie+"=")
	resp, err := newBrowser(t).Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	// Then it is refused and the login keeps waiting.
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	_, err = lb.Wait(t.Context(), 50*time.Millisecond)
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
}
