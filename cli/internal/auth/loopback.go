// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
)

// LoopbackResult is what the redirect handler captured.
type LoopbackResult struct {
	Code  string
	State string
	Err   string
}

// Loopback is a one-shot HTTP listener on 127.0.0.1 for the PKCE redirect.
//
// The browser is not sent to the authorization URL directly: the OS opener
// gets a one-time start URL on this listener (StartURL), whose path is all
// that reaches a process command line. The first request for it binds the
// login to that browser with a cookie and redirects it to the authorization
// URL; a callback is accepted only with that cookie, so the state and the
// PKCE challenge alone, wherever they are read, cannot complete the login.
// The start URL opened by a browser without the cookie after that fails the
// login. On Linux, while the socket tables were readable when the login
// started, requests from a socket the tables list as another local user's
// are refused (refusePeer). The cookie goes to whichever client gets the
// first start response, so a client that is not a browser can also bind it.
type Loopback struct {
	ln     net.Listener
	srv    *http.Server
	result chan LoopbackResult
	// Notice, when set, receives one line for a callback that was REFUSED
	// (state missing or mismatched) so the terminal is not left silent while
	// the listener keeps waiting for a verifiable response.
	Notice func(line string)

	startPath string
	cookie    string
	owner     peerOwner

	// startMu handles one start request at a time, from its first check
	// to the decision whether it bound the login.
	startMu sync.Mutex

	mu        sync.Mutex
	authorize string
	started   bool
	// binding is the cookie value of the browser the login is bound to;
	// each start attempt draws a new one, kept only when that browser got it.
	binding string
	// noticed limits repeated terminal notices (one per line per noticeEvery).
	noticed map[string]time.Time
	// conflict records that the start URL was opened in a second browser,
	// also after the callback arrived: Conflict reports it before the
	// tokens are saved.
	conflict bool
}

// ListenLoopback binds an ephemeral 127.0.0.1 port.
func ListenLoopback(expectedState string) (*Loopback, error) {
	startToken, err := randomURLSafe(32)
	if err != nil {
		return nil, err
	}
	// Decided before the port exists, so no other local user can affect it.
	owner := newPeerOwner()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, cerr.Wrap(cerr.ExitFailure, err, "cannot open a loopback port for the browser redirect").
			WithHint("use `daytona login --device` instead")
	}
	ln = newLimitListener(ln, loopbackMaxConnections)
	lb := &Loopback{ln: ln, owner: owner, result: make(chan LoopbackResult, 1), startPath: "/start/" + startToken, noticed: map[string]time.Time{}}
	lb.cookie = fmt.Sprintf("daytona_login_%d", lb.port())
	mux := http.NewServeMux()
	mux.HandleFunc("/start/", lb.serveStart)
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if lb.refusePeer(w, r) {
			return
		}
		q := r.URL.Query()
		res := LoopbackResult{Code: q.Get("code"), State: q.Get("state"), Err: q.Get("error")}
		stateMismatch := strings.TrimSpace(expectedState) != "" && strings.TrimSpace(res.State) != expectedState
		if res.Err != "" {
			if d := q.Get("error_description"); d != "" {
				res.Err += ": " + d
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if stateMismatch {
			// Refused, not delivered: without the state we cannot tell this
			// response from one a local process forged to abort or spoof the
			// login (RFC 6749 section 4.1.2.1 requires `state` on error redirects
			// too). Say so in the browser AND the terminal, then keep waiting.
			w.WriteHeader(http.StatusBadRequest)
			why := "the response carried no valid state, so it cannot be verified"
			if res.Err != "" {
				why += "; the provider reported: " + res.Err
			}
			_ = loginFailedPage.Execute(w, struct{ Err string }{Err: why + ". Return to the terminal and retry the login from the CLI"})
			lb.notice("bad-state", "ignored a browser callback without a valid state ("+why+"); still waiting — press Ctrl-C to abort")
			return
		}
		// A start request may still be deciding whether it bound the login:
		// its browser can follow the redirect and call back as soon as the
		// response headers arrive. Wait for that decision.
		lb.startMu.Lock()
		bound := lb.boundBrowser(r)
		lb.startMu.Unlock()
		if !bound {
			// The state is right, but the browser is not the one the start
			// URL was opened in.
			w.WriteHeader(http.StatusBadRequest)
			_ = loginFailedPage.Execute(w, struct{ Err string }{Err: "this browser did not start the login (or it blocks cookies for 127.0.0.1). Return to the terminal and retry the login from the CLI, or use `daytona login --device`"})
			lb.notice("unbound-browser", "ignored a browser callback from a browser that did not start this login (or that blocks cookies for 127.0.0.1); still waiting — press Ctrl-C to abort, or use `daytona login --device`")
			return
		}
		if res.Err == "" && res.Code == "" {
			// Neither a code nor an error: a malformed or stray request. Make
			// the failure explicit so the CLI never posts an empty code.
			res.Err = "the authorization response carried neither a code nor an error"
		}
		if res.Err != "" {
			w.WriteHeader(http.StatusBadRequest)
			// html/template contextually escapes the provider-supplied error.
			_ = loginFailedPage.Execute(w, struct{ Err string }{Err: res.Err})
		} else {
			// Neutral: the code still has to be exchanged by the CLI, which
			// may yet fail — the terminal has the final word.
			fmt.Fprint(w, "<html><body><h2>Authorization response received</h2><p>Return to the terminal to finish signing in. You can close this tab.</p></body></html>")
		}
		lb.deliver(res)
	})
	// One request per connection, each with bounded reads and writes, over at
	// most loopbackMaxConnections connections at a time: connections other
	// local processes open to this port cannot use up the process's file
	// descriptors. They can still hold the connections, making the login
	// wait or, when the browser gives up, fail.
	lb.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) }}
	lb.srv.SetKeepAlivesEnabled(false)
	go func() { _ = lb.srv.Serve(ln) }()
	return lb, nil
}

// StartURL records the authorization URL and returns the one-time loopback
// URL to open in the browser instead of it.
func (l *Loopback) StartURL(authorizeURL string) string {
	l.mu.Lock()
	l.authorize = authorizeURL
	l.mu.Unlock()
	return fmt.Sprintf("http://127.0.0.1:%d%s", l.port(), l.startPath)
}

func (l *Loopback) serveStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if l.refusePeer(w, r) {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.URL.Path), []byte(l.startPath)) != 1 {
		http.NotFound(w, r)
		return
	}
	l.startMu.Lock()
	defer l.startMu.Unlock()
	// A request whose client is already gone (it reset or closed the
	// connection, or gave up while queued) is nobody's browser: it neither
	// binds the login nor counts as a second browser.
	if clientGone(r, false) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = loginFailedPage.Execute(w, struct{ Err string }{Err: "the connection that opened the sign-in link was closed. Reload this page, or use `daytona login --device`"})
		l.notice("gone-start", "ignored a sign-in link request whose connection was already closed; still waiting — press Ctrl-C to abort, or use `daytona login --device`")
		return
	}
	l.mu.Lock()
	authorize, started := l.authorize, l.started
	l.mu.Unlock()
	if authorize == "" {
		http.NotFound(w, r)
		return
	}
	if started && !l.boundBrowser(r) {
		// Another browser opened the start URL first: whichever of the two is
		// the user's, the login can no longer be bound to it.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		_ = loginFailedPage.Execute(w, struct{ Err string }{Err: "this sign-in link was already opened in another browser. Return to the terminal and run the login again"})
		l.mu.Lock()
		l.conflict = true
		l.mu.Unlock()
		l.deliver(LoopbackResult{Err: "the sign-in link was opened in another browser before this one; run `daytona login` again"})
		return
	}
	if started {
		http.Redirect(w, r, authorize, http.StatusFound)
		return
	}
	binding, err := randomURLSafe(32)
	if err != nil {
		http.Error(w, "could not start the login", http.StatusInternalServerError)
		return
	}
	// Not Secure: the listener serves plain HTTP on 127.0.0.1, where the
	// browser would never send a Secure cookie back to the callback.
	http.SetCookie(w, &http.Cookie{Name: l.cookie, Value: binding, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, authorize, http.StatusFound)
	flushErr := http.NewResponseController(w).Flush()
	afterStartWrite()
	// The login is bound only to a browser that got the cookie.
	if flushErr != nil || clientGone(r, true) {
		return
	}
	l.mu.Lock()
	l.started, l.binding = true, binding
	l.mu.Unlock()
}

// afterStartWrite runs between writing a start response and checking that
// its client got it; tests replace it.
var afterStartWrite = func() {}

type connKey struct{}

// clientGone reports whether the client of r is gone. Before the response is
// written (written=false): the request was cancelled (net/http saw the client
// close or reset the connection) or, where the platform tells, the
// connection is no longer open. After it, only a reset connection counts:
// a browser may close its side, which also cancels the request, as soon as
// it has read the response.
func clientGone(r *http.Request, written bool) bool {
	if !written && r.Context().Err() != nil {
		return true
	}
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	if lc, ok := c.(*limitConn); ok {
		c = lc.Conn
	}
	return connClosed(c, written)
}

// boundBrowser reports whether r comes from the browser that opened the
// start URL first.
func (l *Loopback) boundBrowser(r *http.Request) bool {
	l.mu.Lock()
	binding := l.binding
	l.mu.Unlock()
	c, err := r.Cookie(l.cookie)
	return err == nil && binding != "" && subtle.ConstantTimeCompare([]byte(c.Value), []byte(binding)) == 1
}

// refusePeer refuses a request that another local user's process sent, or
// that cannot be checked, and reports whether it did. Where the platform
// lists socket owners (Linux, /proc/net/tcp and tcp6, as found when the
// login started):
//   - a listed owner is accepted when it is this process's user; root,
//     because loopback relays (WSL 2's localhost forwarding, container port
//     proxies) run as root and carry the user's own browser; or, when the CLI
//     itself runs as root through sudo, the user who ran sudo. Any other
//     owner gets 403, so a CLI running as root refuses relays of other users.
//   - a socket no table lists comes from outside the tables (a relay such as
//     WSL 2's mirrored networking) and is accepted.
//   - a table that cannot be read gives 503: the request is not checked, so
//     it is not accepted either.
//
// Elsewhere, and where no table was readable when the login started, every
// request is accepted. The start link's cookie binding applies in all cases.
func (l *Loopback) refusePeer(w http.ResponseWriter, r *http.Request) bool {
	uid, status := l.owner(r.RemoteAddr, l.port())
	var code int
	var why string
	switch {
	case status == peerUnsupported || status == peerNotListed:
		return false
	case status == peerListed && acceptedPeer(uid):
		return false
	case status == peerListed:
		code, why = http.StatusForbidden, "this request came from another user's process on this machine"
	default:
		code, why = http.StatusServiceUnavailable, "could not check which user on this machine sent this request; try again"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = loginFailedPage.Execute(w, struct{ Err string }{Err: why + ". Return to the terminal; `daytona login --device` signs in without this local link"})
	l.notice(why, "refused a browser request: "+why+"; still waiting — press Ctrl-C to abort, or use `daytona login --device`")
	return true
}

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

// noticeEvery is how often a notice of one kind is printed at most, so that
// repeated refused requests do not flood the terminal; tests shorten it.
var noticeEvery = 10 * time.Second

// notice prints line unless a notice of the same kind, a fixed string, was
// printed within noticeEvery.
func (l *Loopback) notice(kind, line string) {
	if l.Notice == nil {
		return
	}
	l.mu.Lock()
	last, seen := l.noticed[kind]
	now := time.Now()
	if seen && now.Sub(last) < noticeEvery {
		l.mu.Unlock()
		return
	}
	l.noticed[kind] = now
	l.mu.Unlock()
	l.Notice(line)
}

func (l *Loopback) deliver(res LoopbackResult) {
	select {
	case l.result <- res:
	default:
	}
}

func (l *Loopback) port() int {
	if addr, ok := l.ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return 0
}

// RedirectURI is the registered loopback redirect for this listener.
func (l *Loopback) RedirectURI() string {
	return fmt.Sprintf("http://127.0.0.1:%d/callback", l.port())
}

// Wait blocks for the redirect or ctx/timeout.
// The listener keeps answering after a result, so that a second browser on
// the start URL is still noticed (Conflict); the caller closes it.
func (l *Loopback) Wait(ctx context.Context, timeout time.Duration) (LoopbackResult, error) {
	select {
	case r := <-l.result:
		return r, nil
	case <-time.After(timeout):
		l.Close()
		return LoopbackResult{}, cerr.New(cerr.ExitTimeout, "timed out waiting for the browser login").
			WithHint("run `daytona login` again, or `daytona login --device` on a remote host")
	case <-ctx.Done():
		l.Close()
		return LoopbackResult{}, cerr.New(cerr.ExitInterrupted, "interrupted")
	}
}

// Conflict reports an error when the start URL was opened in a second
// browser, which leaves it open which browser completed the login. Call it
// after exchanging the code, before saving the tokens.
func (l *Loopback) Conflict() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.conflict {
		return nil
	}
	return cerr.New(cerr.ExitAuth, "the sign-in link was also opened in another browser; the login was not saved").
		WithHint("run `daytona login` again, or use `daytona login --device`")
}

// Close stops the listener.
func (l *Loopback) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = l.srv.Shutdown(ctx)
}

// OpenBrowser tries the platform opener; returns an error the caller may
// ignore (it prints the URL as a fallback). It is a variable so tests can
// replace it — the default forks the OS opener, which a test must never do.
var OpenBrowser = openBrowser

func openBrowser(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		if _, err := exec.LookPath("xdg-open"); err != nil {
			return errors.New("xdg-open not found")
		}
		cmd = exec.Command("xdg-open", u)
	}
	return cmd.Start()
}

var loginFailedPage = template.Must(template.New("login-failed").Parse(
	"<html><body><h2>Login failed</h2><p>{{.Err}}</p><p>You can close this tab.</p></body></html>"))

// loopbackMaxConnections bounds the login listener's open connections; a
// browser needs only a few.
const loopbackMaxConnections = 16

// limitListener accepts at most cap(slots) connections at a time; further
// ones wait in the kernel's backlog until one closes.
type limitListener struct {
	net.Listener
	slots     chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
}

func newLimitListener(ln net.Listener, n int) *limitListener {
	return &limitListener{Listener: ln, slots: make(chan struct{}, n), closed: make(chan struct{})}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.closed:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.slots }}, nil
}

func (l *limitListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
