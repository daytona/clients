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
appear in a process command line. The first request for the start URL binds the login to
that browser with a cookie and redirects it to the authorization URL. A callback is
accepted only from that browser: the state alone does not complete the login. When the
start URL is loaded again by a browser without the cookie, the login fails, since it can
no longer tell which of the two browsers is the user's; when that happens after the
callback, Conflict reports it before the tokens are saved. On Linux, requests from a socket
that another local user owns are refused.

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
	binding       string

	server  *http.Server
	results chan callbackResult

	mu       sync.Mutex
	started  bool
	conflict bool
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
	binding, err := randomToken()
	if err != nil {
		return nil, err
	}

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
		binding:       binding,
		results:       make(chan callbackResult, 1),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/start/", s.serveStart)
	mux.HandleFunc("/callback", s.serveCallback)

	s.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, listener := range listeners {
		go func() {
			if err := s.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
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

	s.mu.Lock()
	first := !s.started
	s.started = true
	s.mu.Unlock()

	if !first && !s.boundBrowser(r) {
		s.mu.Lock()
		s.conflict = true
		s.mu.Unlock()
		http.Error(w, "This sign-in link was already opened in another browser (or this browser blocks cookies for localhost). Return to the terminal and run the login again, or log in with an API key: "+internal.BinaryName+" login --api-key.", http.StatusConflict)
		s.deliver(callbackResult{err: fmt.Errorf("the sign-in link was opened in another browser before this one; run '%s login' again", internal.BinaryName)})
		return
	}
	if first {
		http.SetCookie(w, &http.Cookie{Name: s.cookieName, Value: s.binding, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	http.Redirect(w, r, s.authURL, http.StatusFound)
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
	cookie, err := r.Cookie(s.cookieName)
	return err == nil && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(s.binding)) == 1
}

/*
refusePeer answers 403 to a request from a socket that another local user owns, where the
platform tells (Linux), and reports whether it did. A request whose owner is not listed is
accepted, with the cookie binding alone: every loopback socket of a local user is listed, so
it comes from outside the host's socket tables (WSL 2 mirrored networking, where Windows
injects the packets) or the tables cannot be read (some sandboxes, Android).
*/
func (s *CallbackServer) refusePeer(w http.ResponseWriter, r *http.Request) bool {
	uid, known := 0, false
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		uid, known = peerUID(r.RemoteAddr, local.String())
	}

	if !known || acceptedPeer(uid) {
		return false
	}
	http.Error(w, "This request came from another user's process on this machine. Return to the terminal, or log in with an API key: "+internal.BinaryName+" login --api-key.", http.StatusForbidden)
	return true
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

// peerUID is loopbackPeerUID; tests replace it.
var peerUID = loopbackPeerUID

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
