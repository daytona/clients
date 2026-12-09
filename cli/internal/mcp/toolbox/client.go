// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

// Config is shared by the per-host connection pools, never a caller's bearer.
type Config struct {
	Stdio            bool
	APIURL           string
	AllowPrivateDial []netip.Prefix
	Version          string
	// WrapTransport, when set, wraps the guarded transport for observation
	// (the HTTP front end collects response trace IDs). Dialing, the dial
	// guard, proxies and redirects stay with the wrapped transport.
	WrapTransport func(http.RoundTripper) http.RoundTripper
}

type Pool struct {
	config     Config
	privateAPI bool
	client     *http.Client
	transport  *http.Transport
}

func NewPool(ctx context.Context, config Config) *Pool {
	config.AllowPrivateDial = append([]netip.Prefix(nil), config.AllowPrivateDial...)
	p := &Pool{config: config}
	p.privateAPI = config.Stdio && privateAPI(ctx, config.APIURL)
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, ControlContext: p.control}
	// In daytona mcp serve every sandbox of a region shares its proxy's host,
	// so the per-host bound is process-wide, as for the API transport: well
	// above what the per-credential call limits need on HTTP/1.1.
	p.transport = &http.Transport{
		DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
		MaxIdleConns: 128, MaxIdleConnsPerHost: 16, MaxConnsPerHost: 512,
		IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		ExpectContinueTimeout: time.Second, MaxResponseHeaderBytes: 64 << 10,
	}
	if config.Stdio {
		p.transport.Proxy = http.ProxyFromEnvironment
	}
	var transport http.RoundTripper = p.transport
	if config.WrapTransport != nil {
		transport = config.WrapTransport(transport)
	}
	p.client = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return p
}

func (p *Pool) CloseIdleConnections() { p.transport.CloseIdleConnections() }

type Daemon struct {
	pool    *Pool
	base    *url.URL
	token   string
	expires time.Time
}

func (p *Pool) Daemon(access creds.SandboxAccess) (*Daemon, error) {
	base, err := url.Parse(access.URL)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrURL, err)
	}
	if base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && base.Scheme != "http") {
		return nil, ErrURL
	}
	if problem := apiCredentialProblem(access.Token); problem != "" {
		return nil, fmt.Errorf("%w: %s", ErrURL, problem)
	}
	return &Daemon{pool: p, base: base, token: access.Token, expires: access.ExpiresAt}, nil
}

func apiCredentialProblem(token string) string {
	for _, b := range []byte(token) {
		if b < 32 || b > 126 {
			return "invalid sandbox credential"
		}
	}
	if token == "" {
		return "empty sandbox credential"
	}
	return ""
}

func (*Daemon) QuietReads() bool { return false }

// Do implements sandboxtools.Daemon. Only call-local headers are synthesized.
func (d *Daemon) Do(ctx context.Context, req *http.Request, limit int64, opts sandboxtools.DoOptions) (*http.Response, error) {
	if opts.Quiet {
		return nil, ErrQuiet
	}
	if req.URL.IsAbs() || req.URL.Host != "" || !strings.HasPrefix(req.URL.Path, "/") || limit < 0 {
		return nil, ErrURL
	}
	target := *d.base
	target.Path = strings.TrimRight(target.Path, "/") + req.URL.Path
	target.RawPath = strings.TrimRight(d.base.EscapedPath(), "/") + req.URL.EscapedPath()
	target.RawQuery = req.URL.RawQuery
	callCtx := creds.WithTokenRedaction(ctx, d.token)
	out := req.Clone(callCtx)
	out.URL = &target
	out.RequestURI = ""
	out.Host = ""
	out.Header = make(http.Header)
	out.Trailer = nil
	for _, name := range []string{"Content-Type", "Accept"} {
		if v := req.Header.Get(name); v != "" {
			out.Header.Set(name, v)
		}
	}
	out.Header.Set("Authorization", "Bearer "+d.token)
	out.Header.Set("X-Daytona-Source", "mcp")
	out.Header.Set("X-Daytona-SDK-Version", d.pool.config.Version)
	out.Header.Set("User-Agent", fmt.Sprintf("daytona-mcp/%s (%s)", d.pool.config.Version, creds.ClientIdentity(ctx)))
	policy := dialPolicy{insecure: target.Scheme != "https"}
	if d.pool.transport.Proxy != nil {
		proxy, err := d.pool.transport.Proxy(out)
		if err != nil {
			return nil, err
		}
		policy.proxy = proxy != nil
	}
	if policy.proxy && policy.insecure {
		// The dial guard sees only the proxy's address, and the proxy
		// resolves a host name itself, maybe to another address than any
		// lookup here. So plain HTTP goes through a proxy only to an admitted
		// address written in the URL. Refused before any connection, so the
		// request was not delivered.
		address, err := netip.ParseAddr(target.Hostname())
		switch {
		case err != nil:
			return nil, &sandboxtools.OutcomeError{Code: "CONNECTION_FAILED", Message: ErrProxiedHTTPName.Error(), Delivery: sandboxtools.NotDelivered}
		case !d.pool.admitted(address):
			return nil, &sandboxtools.OutcomeError{Code: "CONNECTION_FAILED", Message: ErrHTTPS.Error(), Delivery: sandboxtools.NotDelivered}
		}
	}
	// GotConn precedes any application bytes (and follows TLS). A failure after
	// it is conservatively unknown, even when no complete request was written.
	var connected, expired atomic.Bool
	sendCtx, cancelSend := context.WithCancel(context.WithValue(callCtx, dialPolicyKey{}, policy))
	stopExpiry := func() bool { return false }
	if !d.expires.IsZero() {
		// The token is never sent past its expiry, which for a hosted OAuth
		// caller is its exchange's deadline: a connection still being set up
		// then is abandoned before the request is written.
		timer := time.AfterFunc(time.Until(d.expires), func() {
			if !connected.Load() {
				expired.Store(true)
				cancelSend()
			}
		})
		stopExpiry = timer.Stop
	}
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
		connected.Store(true)
		stopExpiry()
	}}
	out = out.WithContext(httptrace.WithClientTrace(sendCtx, trace))
	if opts.QueryAtSend != nil {
		// The query as of sending, for a time budget in it.
		out.URL.RawQuery = opts.QueryAtSend().Encode()
	}
	if !d.expires.IsZero() && !time.Now().Before(d.expires) {
		stopExpiry()
		cancelSend()
		return nil, tokenExpired()
	}
	resp, err := d.pool.client.Do(out)
	stopExpiry()
	if err != nil {
		cancelSend()
		if expired.Load() && !connected.Load() {
			// The caller mints another token; nothing was sent.
			return nil, tokenExpired()
		}
		delivery := sandboxtools.DeliveryUnknown
		if !connected.Load() {
			delivery = sandboxtools.NotDelivered
		}
		return nil, &sandboxtools.OutcomeError{Code: "CONNECTION_FAILED", Message: creds.RedactTokens(callCtx, err.Error()), Delivery: delivery}
	}
	// The request's context lives until its body is closed.
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancelSend}
	return classify(callCtx, resp, limit)
}

func tokenExpired() error {
	return &sandboxtools.OutcomeError{Status: http.StatusUnauthorized, Code: "UNAUTHORIZED",
		Message: "the sandbox token expired", Delivery: sandboxtools.NotDelivered}
}

// cancelOnClose ends a request's context when its body is closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}
