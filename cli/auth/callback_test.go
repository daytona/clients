// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testState   = "expected-state"
	testAuthURL = "https://idp.example.test/authorize?state=" + testState + "&code_challenge=challenge"
)

type loginOutcome struct {
	code string
	err  error
}

// freeCallbackPort returns a port that is free on both loopback addresses the receiver
// listens on, and makes it the callback port, as the build-time constant would be.
func freeCallbackPort(t *testing.T) string {
	t.Helper()

	for range 20 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("failed to find a free port: %v", err)
		}
		port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)

		freeOnIPv6 := true
		if ipv6LoopbackAvailable() {
			ipv6, err := net.Listen("tcp", net.JoinHostPort("::1", port))
			if err != nil {
				freeOnIPv6 = false
			} else {
				_ = ipv6.Close()
			}
		}
		_ = listener.Close()

		if freeOnIPv6 {
			t.Setenv("DAYTONA_AUTH0_CALLBACK_PORT", port)
			return port
		}
	}

	t.Fatal("found no port free on both loopback addresses")
	return ""
}

// startLogin starts the receiver as the login command does and waits for the login's end
// in the background.
func startLogin(t *testing.T) (*CallbackServer, <-chan loginOutcome) {
	t.Helper()

	freeCallbackPort(t)
	server, err := StartCallbackServer(testState, testAuthURL)
	if err != nil {
		t.Fatalf("failed to start the callback server: %v", err)
	}

	outcome := make(chan loginOutcome, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		code, err := server.Wait()
		outcome <- loginOutcome{code: code, err: err}
	}()

	t.Cleanup(func() {
		// End a login a failed test left waiting, and release its port.
		server.deliver(callbackResult{err: errors.New("test ended")})
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		server.Close()
	})

	return server, outcome
}

/*
newBrowser is an HTTP client with its own cookies that, like a browser, reaches localhost
on loopbackHost, and stops at a redirect so the test can follow it by hand.
*/
func newBrowser(t *testing.T, loopbackHost string) *http.Client {
	t.Helper()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{
		Jar:     jar,
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(address)
				if err != nil {
					return nil, err
				}
				if host != "localhost" {
					return nil, fmt.Errorf("unexpected host %s", host)
				}
				return dialer.DialContext(ctx, "tcp", net.JoinHostPort(loopbackHost, port))
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func get(t *testing.T, client *http.Client, rawURL string) *http.Response {
	t.Helper()

	response, err := client.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	_ = response.Body.Close()
	return response
}

// startedBrowser is the browser the CLI opened: it has loaded the start URL, which
// redirected it to the authorization URL.
func startedBrowser(t *testing.T, server *CallbackServer, loopbackHost string) *http.Client {
	t.Helper()

	browser := newBrowser(t, loopbackHost)
	response := get(t, browser, server.StartURL())
	if response.StatusCode != http.StatusFound || response.Header.Get("Location") != testAuthURL {
		t.Fatalf("start URL answered %d, Location %q; want a redirect to the authorization URL", response.StatusCode, response.Header.Get("Location"))
	}
	return browser
}

func callbackAt(server *CallbackServer, query url.Values) string {
	return fmt.Sprintf("http://localhost:%s/callback?%s", server.port, query.Encode())
}

func callback(t *testing.T, client *http.Client, server *CallbackServer, query url.Values) int {
	t.Helper()

	return get(t, client, callbackAt(server, query)).StatusCode
}

func awaitLogin(t *testing.T, outcome <-chan loginOutcome) loginOutcome {
	t.Helper()

	select {
	case result := <-outcome:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("the login did not end")
		return loginOutcome{}
	}
}

func assertStillWaiting(t *testing.T, outcome <-chan loginOutcome) {
	t.Helper()

	select {
	case result := <-outcome:
		t.Fatalf("the login ended with code %q, error %v; want it to keep waiting", result.code, result.err)
	case <-time.After(300 * time.Millisecond):
	}
}

func assertCode(t *testing.T, outcome <-chan loginOutcome, want string) {
	t.Helper()

	if result := awaitLogin(t, outcome); result.err != nil || result.code != want {
		t.Fatalf("login = %q, %v; want the code %q", result.code, result.err, want)
	}
}

func valid(code string) url.Values {
	return url.Values{"state": {testState}, "code": {code}}
}

func wrongState() url.Values {
	return url.Values{"state": {"wrong"}, "code": {"other"}}
}

func TestCallbackServerReturnsTheCodeOfAValidCallback(t *testing.T) {
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	if status := callback(t, browser, server, valid("the-code")); status != http.StatusOK {
		t.Errorf("status = %d, want %d", status, http.StatusOK)
	}

	assertCode(t, outcome, "the-code")
}

func TestCallbackServerStartURLCarriesNoAuthorizationParameters(t *testing.T) {
	server, _ := startLogin(t)

	start, err := url.Parse(server.StartURL())
	if err != nil {
		t.Fatal(err)
	}

	if start.Scheme != "http" || start.Hostname() != "localhost" || start.Port() != server.port {
		t.Errorf("start URL %s is not on localhost:%s", start, server.port)
	}
	if !strings.HasPrefix(start.Path, "/start/") || start.RawQuery != "" {
		t.Errorf("start URL %s: want a /start/ path without a query", start)
	}
	for _, leaked := range []string{testState, "challenge", "idp.example.test"} {
		if strings.Contains(start.String(), leaked) {
			t.Errorf("start URL %s contains %q", start, leaked)
		}
	}
}

func TestCallbackServerIsReachableOnBothLoopbackAddresses(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			if host == "::1" && !ipv6LoopbackAvailable() {
				t.Skip("this host has no IPv6 loopback")
			}
			server, outcome := startLogin(t)
			browser := startedBrowser(t, server, host)

			if status := callback(t, browser, server, valid("the-code")); status != http.StatusOK {
				t.Fatalf("callback on %s = %d; want %d", host, status, http.StatusOK)
			}
			assertCode(t, outcome, "the-code")
		})
	}
}

func TestCallbackServerAcceptsTheCallbackOnTheOtherLoopbackAddress(t *testing.T) {
	if !ipv6LoopbackAvailable() {
		t.Skip("this host has no IPv6 loopback")
	}
	// Given the browser loaded the start URL over 127.0.0.1.
	server, outcome := startLogin(t)
	started := startedBrowser(t, server, "127.0.0.1")

	// When it reaches localhost over ::1 for the callback, with the same cookies.
	overIPv6 := newBrowser(t, "::1")
	overIPv6.Jar = started.Jar
	status := callback(t, overIPv6, server, valid("the-code"))

	// Then the login completes: the cookie belongs to localhost, not to an address.
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerIsNotReachableOnOtherAddresses(t *testing.T) {
	var external []net.IP
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("failed to list interface addresses: %v", err)
	}
	for _, address := range addresses {
		if network, ok := address.(*net.IPNet); ok && !network.IP.IsLoopback() && !network.IP.IsLinkLocalUnicast() {
			external = append(external, network.IP)
		}
	}
	if len(external) == 0 {
		t.Skip("this host has no non-loopback address")
	}

	server, outcome := startLogin(t)

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for _, ip := range external {
		for _, path := range []string{server.startPath, "/callback?" + wrongState().Encode()} {
			response, err := client.Get(fmt.Sprintf("http://%s%s", net.JoinHostPort(ip.String(), server.port), path))
			if err == nil {
				_ = response.Body.Close()
				t.Errorf("a request to %s reached the callback receiver (status %d)", ip, response.StatusCode)
			}
		}
	}
	assertStillWaiting(t, outcome)
}

func TestCallbackServerRefusesACallbackBeforeTheStartURLIsLoaded(t *testing.T) {
	// Given a login whose start URL no browser has loaded.
	server, outcome := startLogin(t)

	// When a client sends a callback with the state and its own code.
	status := callback(t, newBrowser(t, "127.0.0.1"), server, valid("other-account-code"))

	// Then it is refused and the login keeps waiting for the user's browser.
	if status != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", status, http.StatusBadRequest)
	}
	assertStillWaiting(t, outcome)

	callback(t, startedBrowser(t, server, "127.0.0.1"), server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerRefusesACallbackFromAnotherBrowser(t *testing.T) {
	// Given the browser the CLI opened has started the login.
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	// When another client sends a callback with the state and its own code, a provider
	// error, or a missing code.
	other := newBrowser(t, "127.0.0.1")
	for _, query := range []url.Values{
		valid("other-account-code"),
		{"state": {testState}, "error": {"access_denied"}},
		{"state": {testState}},
	} {
		if status := callback(t, other, server, query); status != http.StatusBadRequest {
			t.Errorf("status for %v = %d, want %d", query, status, http.StatusBadRequest)
		}
	}

	// Then it is refused, the login keeps waiting, and the CLI's own browser still
	// completes it.
	assertStillWaiting(t, outcome)
	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerFailsWhenTheStartURLIsOpenedByASecondBrowser(t *testing.T) {
	// Given another client loaded the start URL before the user's browser.
	server, outcome := startLogin(t)
	first := startedBrowser(t, server, "127.0.0.1")

	// When the user's browser loads it too.
	second := get(t, newBrowser(t, "127.0.0.1"), server.StartURL())

	// Then the login fails visibly, and a callback of the first client that arrives
	// afterwards does not complete it.
	if second.StatusCode != http.StatusConflict {
		t.Errorf("second start: status = %d, want %d", second.StatusCode, http.StatusConflict)
	}
	if response, err := first.Get(callbackAt(server, valid("other-account-code"))); err == nil {
		_ = response.Body.Close()
	}
	result := awaitLogin(t, outcome)
	if result.code != "" || result.err == nil || !strings.Contains(result.err.Error(), "another browser") {
		t.Fatalf("login = %q, %v; want an error about another browser", result.code, result.err)
	}
}

func TestCallbackServerRedirectsAgainWhenTheSameBrowserReloadsTheStartURL(t *testing.T) {
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	reload := get(t, browser, server.StartURL())

	if reload.StatusCode != http.StatusFound || reload.Header.Get("Location") != testAuthURL {
		t.Errorf("reload answered %d, Location %q; want a redirect to the authorization URL", reload.StatusCode, reload.Header.Get("Location"))
	}
	assertStillWaiting(t, outcome)
	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerRefusesAnUnknownStartPath(t *testing.T) {
	server, outcome := startLogin(t)

	for _, path := range []string{"/start/guess", "/start/", server.startPath + "x"} {
		response := get(t, newBrowser(t, "127.0.0.1"), fmt.Sprintf("http://localhost:%s%s", server.port, path))
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want %d", path, response.StatusCode, http.StatusNotFound)
		}
	}

	// A guessed path does not use up the start URL.
	browser := startedBrowser(t, server, "127.0.0.1")
	assertStillWaiting(t, outcome)
	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerSetsAnHttpOnlyLocalhostCookie(t *testing.T) {
	server, _ := startLogin(t)

	response := get(t, newBrowser(t, "127.0.0.1"), server.StartURL())

	cookies := response.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %v; want one", cookies)
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" || cookie.Domain != "" {
		t.Errorf("cookie %s; want HttpOnly, SameSite=Lax, Path=/ and no Domain", cookie)
	}
	if response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("headers %v; want no-store and no-referrer", response.Header)
	}

	// A client that keeps connections alive is answered with Connection: close.
	keepAlive := newBrowser(t, "127.0.0.1")
	keepAlive.Transport.(*http.Transport).DisableKeepAlives = false
	if reload := get(t, keepAlive, server.StartURL()); !reload.Close {
		t.Error("the connection was kept alive")
	}
}

func TestLimitListenerServesAtMostItsLimitAtATime(t *testing.T) {
	// Given a listener limited to two connections, serving two.
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := newLimitListener(inner, 2)
	defer listener.Close()
	for range 3 {
		client, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
	}
	first, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	second, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	// When a third connection is waiting.
	accepted := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()
		}
		accepted <- err
	}()

	// Then it is accepted only once one of the two is closed.
	select {
	case err := <-accepted:
		t.Fatalf("a third connection was accepted (%v) while two were open", err)
	case <-time.After(200 * time.Millisecond):
	}
	_ = first.Close()
	_ = first.Close()
	select {
	case err := <-accepted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the third connection was not accepted after a slot freed")
	}
}

func TestLimitListenerCloseEndsAWaitingAccept(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := newLimitListener(inner, 1)
	client, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	held, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	accepted := make(chan error, 1)
	go func() {
		_, err := listener.Accept()
		accepted <- err
	}()
	_ = listener.Close()

	select {
	case err := <-accepted:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("Accept = %v, want net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Accept kept waiting after Close")
	}
}

// otherUID is a user id that is neither this process's user nor root.
func otherUID() int {
	if os.Getuid() == 4242 {
		return 4243
	}
	return 4242
}

/*
withPeerLookup gives logins started afterwards a socket-owner lookup that answers every
request with lookup.
*/
func withPeerLookup(t *testing.T, lookup func() (int, bool, error)) {
	t.Helper()

	previousProbe, previousUID := probePeerTables, peerUID
	probePeerTables = func() []string { return []string{"fake"} }
	peerUID = func([]string, string, string) (int, bool, error) { return lookup() }
	t.Cleanup(func() { probePeerTables, peerUID = previousProbe, previousUID })
}

// withPeer makes every request look as if it came from a socket uid owns.
func withPeer(t *testing.T, uid int) {
	t.Helper()

	withPeerLookup(t, func() (int, bool, error) { return uid, true, nil })
}

func TestAcceptedPeerTrustsTheSudoUserOnlyForARootCLI(t *testing.T) {
	// Given SUDO_UID names another user.
	t.Setenv("SUDO_UID", strconv.Itoa(otherUID()))

	// Then that user is accepted only when this process runs as root; this process's user
	// and root always are.
	if got := acceptedPeer(otherUID()); got != (os.Getuid() == 0) {
		t.Errorf("acceptedPeer(SUDO_UID) = %v with uid %d", got, os.Getuid())
	}
	if !acceptedPeer(0) || !acceptedPeer(os.Getuid()) {
		t.Error("root or this process's user was refused")
	}
	t.Setenv("SUDO_UID", "")
	if acceptedPeer(otherUID()) {
		t.Error("another user was accepted without SUDO_UID")
	}
}

func TestCallbackServerAcceptsTheSudoUserWhenRunningAsRoot(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs the CLI to run as root")
	}
	// Given the CLI runs through sudo, and the browser as the user who ran it.
	t.Setenv("SUDO_UID", "4242")
	withPeer(t, 4242)
	server, _ := startLogin(t)

	// Then that user's browser can start the login, and another user's cannot.
	startedBrowser(t, server, "127.0.0.1")
	withPeer(t, 4243)
	if status := get(t, newBrowser(t, "127.0.0.1"), server.StartURL()).StatusCode; status != http.StatusForbidden {
		t.Errorf("another user's start = %d, want %d", status, http.StatusForbidden)
	}
}

func TestCallbackServerReportsASecondBrowserThatOpensTheLinkAfterTheCallback(t *testing.T) {
	// Given the first browser opened the link and completed the sign-in.
	server, outcome := startLogin(t)
	first := startedBrowser(t, server, "127.0.0.1")
	callback(t, first, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
	if err := server.Conflict(); err != nil {
		t.Fatalf("Conflict before a second browser = %v", err)
	}

	// When another browser opens the link before the CLI saved the tokens.
	second := get(t, newBrowser(t, "127.0.0.1"), server.StartURL())

	// Then that browser is told, and the login reports the conflict.
	if second.StatusCode != http.StatusConflict {
		t.Errorf("second start = %d, want %d", second.StatusCode, http.StatusConflict)
	}
	server.Close()
	if err := server.Conflict(); err == nil || !strings.Contains(err.Error(), "not saved") {
		t.Errorf("Conflict = %v; want the login not saved", err)
	}
}

func TestCallbackServerRefusesRequestsFromAnotherLocalUser(t *testing.T) {
	// Given requests come from sockets another local user owns.
	var owner atomic.Int64
	owner.Store(int64(otherUID()))
	withPeerLookup(t, func() (int, bool, error) { return int(owner.Load()), true, nil })
	server, outcome := startLogin(t)
	other := newBrowser(t, "127.0.0.1")

	// When such a client loads the start URL and sends a callback.
	start := get(t, other, server.StartURL())
	status := callback(t, other, server, valid("other-account-code"))

	// Then both are refused, the start URL is not used up, and the user's browser still
	// completes the login.
	if start.StatusCode != http.StatusForbidden || status != http.StatusForbidden {
		t.Errorf("start = %d, callback = %d; want %d for both", start.StatusCode, status, http.StatusForbidden)
	}
	assertStillWaiting(t, outcome)
	owner.Store(int64(os.Getuid()))
	browser := startedBrowser(t, server, "127.0.0.1")
	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerAcceptsRequestsRelayedByRoot(t *testing.T) {
	// Given requests arrive through a loopback relay that root owns.
	withPeerLookup(t, func() (int, bool, error) { return 0, true, nil })
	server, outcome := startLogin(t)

	// When the browser starts and completes the login.
	browser := startedBrowser(t, server, "127.0.0.1")
	callback(t, browser, server, valid("the-code"))

	// Then the login completes.
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerIgnoresAWrongStateAndKeepsWaiting(t *testing.T) {
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	for _, query := range []url.Values{
		wrongState(),
		{"code": {"other"}},
		{"state": {"wrong"}, "error": {"access_denied"}},
		{"state": {"wrong"}},
	} {
		if status := callback(t, browser, server, query); status != http.StatusBadRequest {
			t.Errorf("status for %v = %d, want %d", query, status, http.StatusBadRequest)
		}
	}
	assertStillWaiting(t, outcome)

	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerSurvivesConcurrentWrongStateRequests(t *testing.T) {
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	var wg sync.WaitGroup
	statuses := make([]int, 8)
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if response, err := browser.Get(callbackAt(server, wrongState())); err == nil {
				_ = response.Body.Close()
				statuses[i] = response.StatusCode
			}
		}()
	}
	wg.Wait()
	for i, status := range statuses {
		if status != http.StatusBadRequest {
			t.Errorf("request %d: status = %d, want %d", i, status, http.StatusBadRequest)
		}
	}
	assertStillWaiting(t, outcome)

	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerKeepsTheCodeWhenAWrongStateRequestFollows(t *testing.T) {
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	callback(t, browser, server, valid("the-code"))
	// The receiver may already be shutting down; either way the request must not change the outcome.
	if response, err := browser.Get(callbackAt(server, wrongState())); err == nil {
		_ = response.Body.Close()
	}

	assertCode(t, outcome, "the-code")
}

func TestCallbackServerKeepsTheFirstOfTwoValidCallbacks(t *testing.T) {
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	// The first callback is answered before the second is sent, as when the page is reloaded.
	if status := callback(t, browser, server, valid("first")); status != http.StatusOK {
		t.Errorf("first callback: status = %d, want %d", status, http.StatusOK)
	}
	// The receiver may already be shutting down; either way the request must not change the outcome.
	if response, err := browser.Get(callbackAt(server, valid("second"))); err == nil {
		_ = response.Body.Close()
	}

	assertCode(t, outcome, "first")
}

func TestCallbackServerEndsTheLoginOnAProviderErrorWithTheExpectedState(t *testing.T) {
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	status := callback(t, browser, server, url.Values{
		"state":             {testState},
		"error":             {"access_denied"},
		"error_description": {"not allowed"},
	})
	if status != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", status, http.StatusUnauthorized)
	}

	result := awaitLogin(t, outcome)
	if result.err == nil || result.err.Error() != "access_denied: not allowed" {
		t.Fatalf("login = %q, %v; want the provider error", result.code, result.err)
	}
}

func TestCallbackServerEndsTheLoginWhenAValidCallbackHasNoCode(t *testing.T) {
	server, outcome := startLogin(t)
	browser := startedBrowser(t, server, "127.0.0.1")

	if status := callback(t, browser, server, url.Values{"state": {testState}}); status != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", status, http.StatusBadRequest)
	}

	result := awaitLogin(t, outcome)
	if result.err == nil || !strings.Contains(result.err.Error(), "no code") {
		t.Fatalf("login = %q, %v; want a missing code error", result.code, result.err)
	}
}

func TestCallbackServerFailsWhenThePortIsTaken(t *testing.T) {
	hosts := []string{"127.0.0.1"}
	if ipv6LoopbackAvailable() {
		hosts = append(hosts, "::1")
	}
	for _, host := range hosts {
		t.Run(host, func(t *testing.T) {
			port := freeCallbackPort(t)
			taken, err := net.Listen("tcp", net.JoinHostPort(host, port))
			if err != nil {
				t.Fatalf("failed to take the port: %v", err)
			}
			defer taken.Close()

			_, err = StartCallbackServer(testState, testAuthURL)
			if err == nil || !strings.Contains(err.Error(), port) {
				t.Fatalf("StartCallbackServer error = %v; want an error naming port %s", err, port)
			}

			// The failed login keeps nothing bound: every loopback address the test did not
			// take is free again.
			for _, other := range hosts {
				if other == host {
					continue
				}
				listener, err := net.Listen("tcp", net.JoinHostPort(other, port))
				if err != nil {
					t.Fatalf("port %s is still bound on %s after the failed login: %v", port, other, err)
				}
				_ = listener.Close()
			}
		})
	}
}

/*
withConnStates makes the next start-request connection checks report states, in order (0:
unknown), and the real state after them.
*/
func withConnStates(t *testing.T, states ...uint8) {
	t.Helper()

	var mu sync.Mutex
	previous := connState
	connState = func(conn net.Conn) (uint8, bool) {
		mu.Lock()
		defer mu.Unlock()
		if len(states) == 0 {
			return previous(conn)
		}
		state := states[0]
		states = states[1:]
		return state, state != 0
	}
	t.Cleanup(func() { connState = previous })
}

const tcpClose = 7

func TestCallbackServerIgnoresAStartWhoseClientIsGoneBeforeTheResponse(t *testing.T) {
	for name, state := range map[string]uint8{"reset": tcpClose, "gave up": tcpCloseWait} {
		t.Run(name, func(t *testing.T) {
			// Given a start request whose client is gone when it is handled.
			withConnStates(t, state)
			server, outcome := startLogin(t)
			gone := get(t, newBrowser(t, "127.0.0.1"), server.StartURL())

			// Then it got no cookie and did not start the login: the user's browser is
			// still the first one and completes it.
			if len(gone.Cookies()) != 0 || gone.StatusCode == http.StatusFound {
				t.Errorf("gone client got %d with cookies %v", gone.StatusCode, gone.Cookies())
			}
			browser := startedBrowser(t, server, "127.0.0.1")
			callback(t, browser, server, valid("the-code"))
			assertCode(t, outcome, "the-code")
			if err := server.Conflict(); err != nil {
				t.Errorf("Conflict = %v", err)
			}
		})
	}
}

func TestCallbackServerDoesNotBindAClientThatResetsAfterTheResponse(t *testing.T) {
	// Given a start request whose client resets the connection right after the response.
	withConnStates(t, tcpEstablished, tcpClose)
	server, outcome := startLogin(t)
	gone := newBrowser(t, "127.0.0.1")
	get(t, gone, server.StartURL())

	// Then the cookie it was sent binds nothing, before and after the user's browser binds
	// the login, and the user's browser completes it.
	if status := callback(t, gone, server, valid("other-code")); status != http.StatusBadRequest {
		t.Errorf("callback with the unbound cookie = %d, want %d", status, http.StatusBadRequest)
	}
	browser := startedBrowser(t, server, "127.0.0.1")
	if status := callback(t, gone, server, valid("other-code")); status != http.StatusBadRequest {
		t.Errorf("callback with the unbound cookie after the user bound = %d, want %d", status, http.StatusBadRequest)
	}
	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerRefusesAnEmptyCookieBeforeAnyStart(t *testing.T) {
	// Given a login whose start URL no browser has loaded, so nothing is bound yet.
	server, outcome := startLogin(t)

	// When a client sends a callback with the state and an empty login cookie.
	request, err := http.NewRequest(http.MethodGet, callbackAt(server, valid("other-code")), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Cookie", server.cookieName+"=")
	response, err := newBrowser(t, "127.0.0.1").Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()

	// Then it is refused and the login keeps waiting.
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", response.StatusCode, http.StatusBadRequest)
	}
	assertStillWaiting(t, outcome)
}

func TestCallbackServerTreatsAnUnknownConnectionStateAsConnected(t *testing.T) {
	// Given a host that cannot tell the TCP state of a connection (macOS, Windows).
	withConnStates(t, 0, 0)
	server, outcome := startLogin(t)

	// Then the browser that loads the start URL is bound and completes the login.
	browser := startedBrowser(t, server, "127.0.0.1")
	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerChecksACallbackOnlyAfterItsStartRequestCommitted(t *testing.T) {
	// Given the start request's handler is held after its response was sent, until the
	// browser's callback has reached the server.
	callbackArrived := make(chan struct{})
	var lookups atomic.Int32
	withPeerLookup(t, func() (int, bool, error) {
		if lookups.Add(1) == 2 {
			close(callbackArrived)
		}
		return os.Getuid(), true, nil
	})
	var checks atomic.Int32
	previous := connState
	connState = func(net.Conn) (uint8, bool) {
		if checks.Add(1) == 2 {
			<-callbackArrived
		}
		return tcpEstablished, true
	}
	t.Cleanup(func() { connState = previous })
	server, outcome := startLogin(t)
	browser := newBrowser(t, "127.0.0.1")
	started := make(chan error, 1)
	go func() {
		response, err := browser.Get(server.StartURL())
		if err == nil {
			_ = response.Body.Close()
		}
		started <- err
	}()
	if err := <-started; err != nil {
		t.Fatal(err)
	}

	// When the browser sends the callback at once.
	status := callback(t, browser, server, valid("the-code"))

	// Then the callback waits for the start request to commit, and completes the login.
	if status != http.StatusOK {
		t.Errorf("callback = %d, want %d", status, http.StatusOK)
	}
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerBindsAClientThatClosesAfterReadingTheResponse(t *testing.T) {
	// Given a browser that closes its connection once it has read the start response.
	withConnStates(t, tcpEstablished, tcpCloseWait)
	server, outcome := startLogin(t)
	startedBrowser(t, server, "127.0.0.1")

	// Then it is the first browser: a second one gets 409, and its callback completes.
	if status := get(t, newBrowser(t, "127.0.0.1"), server.StartURL()).StatusCode; status != http.StatusConflict {
		t.Errorf("second browser = %d, want %d", status, http.StatusConflict)
	}
	result := awaitLogin(t, outcome)
	if result.err == nil || !strings.Contains(result.err.Error(), "another browser") {
		t.Fatalf("login = %q, %v; want the conflict", result.code, result.err)
	}
}
