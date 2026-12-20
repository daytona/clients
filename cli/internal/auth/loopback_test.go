// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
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
	prev := peerUID
	peerUID = func(string, int) (int, bool) { return os.Getuid() + 1, true }
	t.Cleanup(func() { peerUID = prev })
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
	prev := peerUID
	peerUID = func(string, int) (int, bool) { return 0, true }
	t.Cleanup(func() { peerUID = prev })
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
