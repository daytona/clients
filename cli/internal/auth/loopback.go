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
// login. On Linux, requests from a socket another local user owns are refused.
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
	binding   string

	mu        sync.Mutex
	authorize string
	started   bool
}

// ListenLoopback binds an ephemeral 127.0.0.1 port.
func ListenLoopback(expectedState string) (*Loopback, error) {
	startToken, err := randomURLSafe(32)
	if err != nil {
		return nil, err
	}
	binding, err := randomURLSafe(32)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, cerr.Wrap(cerr.ExitFailure, err, "cannot open a loopback port for the browser redirect").
			WithHint("use `daytona login --device` instead")
	}
	lb := &Loopback{ln: ln, result: make(chan LoopbackResult, 1), startPath: "/start/" + startToken, binding: binding}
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
			lb.notice("ignored a browser callback without a valid state (" + why + "); still waiting — press Ctrl-C to abort")
			return
		}
		if !lb.boundBrowser(r) {
			// The state is right, but the browser is not the one the start
			// URL was opened in.
			w.WriteHeader(http.StatusBadRequest)
			_ = loginFailedPage.Execute(w, struct{ Err string }{Err: "this browser did not start the login. Return to the terminal and retry the login from the CLI"})
			lb.notice("ignored a browser callback from a browser that did not start this login; still waiting — press Ctrl-C to abort")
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
	lb.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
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
	l.mu.Lock()
	authorize, first := l.authorize, !l.started
	l.started = true
	l.mu.Unlock()
	if authorize == "" {
		http.NotFound(w, r)
		return
	}
	if !first && !l.boundBrowser(r) {
		// Another browser opened the start URL first: whichever of the two is
		// the user's, the login can no longer be bound to it.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		_ = loginFailedPage.Execute(w, struct{ Err string }{Err: "this sign-in link was already opened in another browser. Return to the terminal and run the login again"})
		l.deliver(LoopbackResult{Err: "the sign-in link was opened in another browser before this one; run `daytona login` again"})
		return
	}
	if first {
		http.SetCookie(w, &http.Cookie{Name: l.cookie, Value: l.binding, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	http.Redirect(w, r, authorize, http.StatusFound)
}

// boundBrowser reports whether r comes from the browser that opened the
// start URL first.
func (l *Loopback) boundBrowser(r *http.Request) bool {
	c, err := r.Cookie(l.cookie)
	return err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(l.binding)) == 1
}

// refusePeer answers 403 to a request from a socket that another local user
// owns, where the platform tells (Linux), and reports whether it did. A
// socket root owns is accepted: loopback relays (WSL 2's localhost
// forwarding, container port proxies) run as root and carry the user's own
// browser.
func (l *Loopback) refusePeer(w http.ResponseWriter, r *http.Request) bool {
	uid, known := peerUID(r.RemoteAddr, l.port())
	if !known || uid == os.Getuid() || uid == 0 {
		return false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_ = loginFailedPage.Execute(w, struct{ Err string }{Err: "this request came from another user's process on this machine"})
	l.notice("refused a browser request from another user's process on this machine; still waiting — press Ctrl-C to abort")
	return true
}

func (l *Loopback) notice(line string) {
	if l.Notice != nil {
		l.Notice(line)
	}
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
func (l *Loopback) Wait(ctx context.Context, timeout time.Duration) (LoopbackResult, error) {
	defer l.Close()
	select {
	case r := <-l.result:
		return r, nil
	case <-time.After(timeout):
		return LoopbackResult{}, cerr.New(cerr.ExitTimeout, "timed out waiting for the browser login").
			WithHint("run `daytona login` again, or `daytona login --device` on a remote host")
	case <-ctx.Done():
		return LoopbackResult{}, cerr.New(cerr.ExitInterrupted, "interrupted")
	}
}

// Close stops the listener.
func (l *Loopback) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = l.srv.Shutdown(ctx)
}

// peerUID is loopbackPeerUID; tests replace it.
var peerUID = loopbackPeerUID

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
