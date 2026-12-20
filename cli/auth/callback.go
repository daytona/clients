// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/daytona/clients/cli/config"
	"github.com/daytona/clients/cli/internal"
)

//go:embed auth_success.html
var successHTML []byte

// callbackResult is how a login callback ended: an authorization code, or the reason there is none.
type callbackResult struct {
	code string
	err  error
}

/*
CallbackServer receives the browser login on the loopback interface and returns the
authorization code the identity provider redirects the browser back with.

It listens on both 127.0.0.1 and ::1, because the redirect URI names localhost and some
hosts resolve that to ::1 first.

The browser is not sent to the authorization URL directly: the CLI opens and prints a
one-time start URL on this server (StartURL), so the state and the PKCE challenge never
appear in a process command line. The first request for the start URL whose response
reaches a connected client binds the login to that browser with a cookie and redirects it
to the authorization URL; a request whose client is gone (it reset the connection, or gave
up while waiting) binds nothing, so it cannot make the user's browser a second one. A
callback is accepted only from that browser: the state alone does not complete the login.
A callback that arrives while a start request is still being handled waits for it. When the
start URL is loaded again by a browser without the cookie, the login fails, since it can
no longer tell which of the two browsers is the user's; when that happens after the
callback, Conflict reports it before the tokens are saved. On Linux, requests from a socket
that another local user owns are refused (see refusePeer).

Each loopback listener serves at most maxLoginConnections connections at a time, without
keep-alive, so a flood of connections from another process cannot exhaust this process's
file descriptors. Another local process cannot complete the login, but it can make it fail
or wait: a flood keeps the browser from being served while it lasts, and a request whose
owner the socket tables do not list (or any request where there is no owner lookup) that
binds first makes the user's browser a second one. The user then runs the login again.

A callback with the wrong state, or from another browser, is refused and the server keeps
waiting. The first accepted callback ends the login, with its code or with the provider's
error; later requests cannot change that outcome. The server keeps answering until Close,
so that a second browser on the start URL is still noticed while the code is exchanged.
*/
type CallbackServer struct {
	port          string
	expectedState string
	authURL       string
	startPath     string
	cookieName    string
	// peerTables are the socket tables the owner lookup reads, fixed when the login
	// starts; none means there is no lookup on this host.
	peerTables []string

	server  *http.Server
	results chan callbackResult

	startMu  sync.Mutex
	mu       sync.Mutex
	started  bool
	conflict bool
	// binding is the cookie value of the browser that loaded the start URL first; empty
	// until then.
	binding string
}

/*
StartCallbackServer starts receiving the login whose authorization URL is authURL and
whose state is expectedState, on the callback port. It fails when the port is taken on
either loopback address, so the browser is never sent to another process.
*/
func StartCallbackServer(expectedState, authURL string) (*CallbackServer, error) {
	startToken, err := randomToken()
	if err != nil {
		return nil, err
	}
	// Probed before the port is open, so no other user can influence the answer.
	tables := probePeerTables()

	port := config.GetAuth0CallbackPort()
	listeners, err := listenLoopback(port)
	if err != nil {
		return nil, fmt.Errorf("failed to listen for the login callback on port %s: %w", port, err)
	}

	s := &CallbackServer{
		port:          port,
		expectedState: expectedState,
		authURL:       authURL,
		startPath:     "/start/" + startToken,
		cookieName:    "daytona_login_" + port,
		peerTables:    tables,
		results:       make(chan callbackResult, 1),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/start/", s.serveStart)
	mux.HandleFunc("/callback", s.serveCallback)

	s.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, connContextKey{}, conn)
		},
	}
	s.server.SetKeepAlivesEnabled(false)
	for _, listener := range listeners {
		go func() {
			if err := s.server.Serve(newLimitListener(listener, maxLoginConnections)); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.deliver(callbackResult{err: fmt.Errorf("login callback server failed: %w", err)})
			}
		}()
	}

	return s, nil
}

/*
StartURL is the one-time URL to open in the browser instead of the authorization URL. Its
host is localhost, as in the redirect URI, so the cookie it sets is sent with the callback
whichever loopback address the browser reaches.
*/
func (s *CallbackServer) StartURL() string {
	return fmt.Sprintf("http://localhost:%s%s", s.port, s.startPath)
}

// Wait blocks until the login ends and returns its authorization code. The server keeps
// running; the caller closes it.
func (s *CallbackServer) Wait() (string, error) {
	result := <-s.results
	if result.err != nil {
		return "", result.err
	}
	return result.code, nil
}

// Conflict reports an error when the start URL was opened in a second browser, which leaves
// it open which browser completed the login. Call it after exchanging the code and after
// Close, before saving the tokens.
func (s *CallbackServer) Conflict() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.conflict {
		return nil
	}
	return fmt.Errorf("the sign-in link was also opened in another browser, so the login was not saved; run '%s login' again", internal.BinaryName)
}

// Close stops the server. Shutdown lets in-flight responses, such as the success page,
// reach the browser, and releases the port so a retried login can bind it again.
func (s *CallbackServer) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.server.Shutdown(ctx); err != nil {
		_ = s.server.Close()
	}
}

func (s *CallbackServer) serveStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.refusePeer(w, r) {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.URL.Path), []byte(s.startPath)) != 1 {
		http.NotFound(w, r)
		return
	}

	// One start request at a time, so that only one can become the first browser.
	s.startMu.Lock()
	defer s.startMu.Unlock()

	// A request whose client is already gone (it reset the connection, or gave up while
	// the request waited in the accept queue) is neither the first browser nor a second one.
	if !s.clientConnected(r, false) {
		return
	}

	s.mu.Lock()
	started := s.started
	s.mu.Unlock()

	if started {
		if !s.boundBrowser(r) {
			s.mu.Lock()
			s.conflict = true
			s.mu.Unlock()
			http.Error(w, "This sign-in link was already opened in another browser (or this browser blocks cookies for localhost). Return to the terminal and run the login again, or log in with an API key: "+internal.BinaryName+" login --api-key.", http.StatusConflict)
			s.deliver(callbackResult{err: fmt.Errorf("the sign-in link was opened in another browser before this one; run '%s login' again", internal.BinaryName)})
			return
		}
		http.Redirect(w, r, s.authURL, http.StatusFound)
		return
	}

	// Each attempt gets its own binding, committed only once its response was written to a
	// client that is still connected; a cookie of an attempt that was not committed binds
	// nothing.
	binding, err := randomToken()
	if err != nil {
		http.Error(w, "Could not start the login. Return to the terminal and run the login again.", http.StatusInternalServerError)
		return
	}
	// The whole response is its header, without a body, so a browser that closes the
	// connection after reading it leaves nothing unread and closes it normally (FIN), which
	// the check after the response accepts; a reset there means it was not read.
	http.SetCookie(w, &http.Cookie{Name: s.cookieName, Value: binding, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	w.Header().Set("Location", s.authURL)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusFound)
	if err := http.NewResponseController(w).Flush(); err != nil || !s.clientConnected(r, true) {
		return
	}

	s.mu.Lock()
	s.started = true
	s.binding = binding
	s.mu.Unlock()
}

func (s *CallbackServer) serveCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.refusePeer(w, r) {
		return
	}

	query := r.URL.Query()
	if query.Get("state") != s.expectedState {
		http.Error(w, "State invalid", http.StatusBadRequest)
		return
	}
	// The browser can send the callback as soon as it has the start response, before that
	// request has committed its binding; wait for it.
	s.startMu.Lock()
	s.startMu.Unlock() //nolint:staticcheck // an empty critical section: only waits for an in-flight start
	if !s.boundBrowser(r) {
		http.Error(w, "This browser did not start the login (or it blocks cookies for localhost). Return to the terminal and run the login again, or log in with an API key: "+internal.BinaryName+" login --api-key.", http.StatusBadRequest)
		return
	}

	// An identity provider that refuses the login (e.g. an Auth0 post-login deny)
	// redirects back with an error and no code; show its reason instead of "no code".
	if providerError := query.Get("error"); providerError != "" {
		description := query.Get("error_description")
		http.Error(w, description, http.StatusUnauthorized)
		s.deliver(callbackResult{err: fmt.Errorf("%s: %s", providerError, description)})
		return
	}

	code := query.Get("code")
	if code == "" {
		http.Error(w, "No code", http.StatusBadRequest)
		s.deliver(callbackResult{err: errors.New("no code in callback")})
		return
	}

	w.Header().Set("Content-Type", "text/html")
	_, _ = w.Write(successHTML)
	s.deliver(callbackResult{code: code})
}

// boundBrowser reports whether r comes from the browser that loaded the start URL first.
func (s *CallbackServer) boundBrowser(r *http.Request) bool {
	s.mu.Lock()
	binding := s.binding
	s.mu.Unlock()
	cookie, err := r.Cookie(s.cookieName)
	return binding != "" && err == nil && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(binding)) == 1
}

// Linux TCP states (include/net/tcp_states.h).
const (
	tcpEstablished = 1
	tcpCloseWait   = 8
)

/*
clientConnected reports whether the client of r is still connected, as far as this host
tells. Before the response, the connection must be established: a client that already sent
its FIN (gave up) or reset the connection is gone. After the response was written, a FIN is
fine (a browser may close once it has read the response), but a reset means the response
may never have been read. Where the TCP state cannot be read, only a request whose context
net/http already canceled (the client went away) counts as gone.
*/
func (s *CallbackServer) clientConnected(r *http.Request, responded bool) bool {
	if !responded && r.Context().Err() != nil {
		return false
	}
	conn, ok := r.Context().Value(connContextKey{}).(net.Conn)
	if !ok {
		return true
	}
	state, ok := connState(conn)
	if !ok {
		return true
	}
	return state == tcpEstablished || (responded && state == tcpCloseWait)
}

// connContextKey keys the request's connection in its context.
type connContextKey struct{}

/*
refusePeer refuses a request that the socket tables say another local user sent, where the
host has them (Linux), and reports whether it did:
  - no tables when the login started (no /proc, or not readable: some sandboxes, Android):
    accepted, with the cookie binding alone, as on other platforms;
  - a table that cannot be read now: 503, because another user can cause that (by
    exhausting this process's file descriptors), so it is never taken for "not listed";
  - the client socket is not listed: accepted, with the cookie binding alone. Every loopback
    socket of a local user is listed, so it comes from outside the host's socket tables
    (WSL 2 mirrored networking, where Windows injects the packets);
  - listed, and not an accepted owner (acceptedPeer): 403.
*/
func (s *CallbackServer) refusePeer(w http.ResponseWriter, r *http.Request) bool {
	if len(s.peerTables) == 0 {
		return false
	}

	uid, listed, err := 0, false, errors.New("no server address")
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		uid, listed, err = peerUID(s.peerTables, r.RemoteAddr, local.String())
	}

	switch {
	case err != nil:
		http.Error(w, "Could not check which user on this machine sent this request. Try again, or log in with an API key: "+internal.BinaryName+" login --api-key.", http.StatusServiceUnavailable)
		return true
	case !listed || acceptedPeer(uid):
		return false
	default:
		http.Error(w, "This request came from another user's process on this machine. Return to the terminal, or log in with an API key: "+internal.BinaryName+" login --api-key.", http.StatusForbidden)
		return true
	}
}

/*
acceptedPeer reports whether a request from a socket uid owns may take part in the login:
this process's user; root, because loopback relays (WSL 2's localhost forwarding, container
port proxies) run as root and carry the user's own browser; and, when the CLI itself runs
as root through sudo, the user who ran sudo.
*/
func acceptedPeer(uid int) bool {
	self := os.Getuid()
	if uid == self || uid == 0 {
		return true
	}
	if self != 0 {
		return false
	}
	sudo, err := strconv.Atoi(strings.TrimSpace(os.Getenv("SUDO_UID")))
	return err == nil && uid == sudo
}

// deliver keeps the first result; any later one is dropped.
func (s *CallbackServer) deliver(result callbackResult) {
	select {
	case s.results <- result:
	default:
	}
}

// probePeerTables, peerUID and connState are peerTables, loopbackPeerUID and tcpState;
// tests replace them.
var (
	probePeerTables = peerTables
	peerUID         = loopbackPeerUID
	connState       = tcpState
)

// maxLoginConnections bounds the connections each login listener serves at a time. A
// browser opens a handful; further connections wait in the kernel's accept queue.
const maxLoginConnections = 32

// limitListener accepts at most a fixed number of connections at a time.
type limitListener struct {
	net.Listener
	slots chan struct{}
	done  chan struct{}
	close sync.Once
}

func newLimitListener(listener net.Listener, n int) *limitListener {
	return &limitListener{Listener: listener, slots: make(chan struct{}, n), done: make(chan struct{})}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitConn{Conn: conn, release: sync.OnceFunc(func() { <-l.slots })}, nil
}

func (l *limitListener) Close() error {
	l.close.Do(func() { close(l.done) })
	return l.Listener.Close()
}

// limitConn frees its listener's slot when it is closed.
type limitConn struct {
	net.Conn
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

/*
listenLoopback listens on port on the IPv4 and the IPv6 loopback address. The IPv6
listener is skipped only on a host without IPv6 loopback; when the port is taken on
either address, the login fails rather than leaving the browser to reach another process.
*/
func listenLoopback(port string) ([]net.Listener, error) {
	ipv4, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return nil, err
	}

	ipv6, err := net.Listen("tcp", net.JoinHostPort("::1", port))
	if err != nil {
		if !ipv6LoopbackAvailable() {
			return []net.Listener{ipv4}, nil
		}
		_ = ipv4.Close()
		return nil, err
	}

	return []net.Listener{ipv4, ipv6}, nil
}

func ipv6LoopbackAvailable() bool {
	listener, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}
