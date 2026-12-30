// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package api is the handwritten HTTP transport over the generated wire types
// (gen/api). Credentials are opaque bearers: the client
// sends `Authorization: Bearer <credential>` and maps the server's answer to
// the CLI's exit-code vocabulary. It only refuses a bearer that is not
// printable ASCII (CredentialProblem) and never inspects it otherwise.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
)

// Source is the X-Daytona-Source attribution value. Together with
// X-Daytona-SDK-Version and User-Agent it is the client-identity triple every
// Daytona client sends so usage per client and version
// can be tracked server-side.
const Source = "cli"

// Client talks to one API base URL with one credential.
type Client struct {
	BaseURL string
	// ConfiguredURL is the API URL the CLI was configured with (--api-url,
	// DAYTONA_V2_API_URL, the profile, the default); New sets it to its base
	// URL. A regional copy (WithBaseURL) keeps it: it decides whether a URL
	// the API hands out may use plain http (ServedURLAllowed). Empty means
	// BaseURL.
	ConfiguredURL string
	Credential    string // opaque bearer; empty = unauthenticated
	HTTP          *http.Client
	UserAgent     string
	Version       string // sent as X-Daytona-SDK-Version
	// Source overrides the attribution value for clients embedded in another surface.
	Source string
	// Debug, when set, receives one line per request/response.
	Debug func(format string, a ...any)
	// OnUnauthorized, when set, is consulted once per arming after a 401 with
	// the credential that was refused: it may return a replacement bearer
	// (e.g. a project key minted with the current credential), and the
	// request is retried once with it.
	// Returning "" keeps the original 401. A client is armed when built, and
	// RearmUnauthorized arms it again.
	OnUnauthorized func(ctx context.Context, rejected string) (string, error)
	// RetryForbidden widens the OnUnauthorized trigger to 403: set when the
	// Credential is a CACHED exchanged key, which may have been minted under
	// a since-widened ceiling (or revoked) — the exchange then re-evaluates
	// against the server instead of failing until the cache entry expires.
	RetryForbidden bool
	// TransportForBase, when set, gives each regional copy (WithBaseURL) a
	// transport bound to that base, for transports that may only talk to the
	// API host they were built for (the MCP server's relay signer).
	TransportForBase func(base string) http.RoundTripper
	exchanged        bool
	// baseErr refuses every request of a copy whose base URL
	// ServedURLAllowed refuses (WithBaseURL).
	baseErr error
}

// New builds a Client with sane timeouts that follows no redirect.
func New(baseURL, credential, version string) *Client {
	return &Client{
		BaseURL:       strings.TrimRight(baseURL, "/"),
		ConfiguredURL: strings.TrimRight(baseURL, "/"),
		Credential:    credential,
		HTTP:          &http.Client{Timeout: 60 * time.Second, CheckRedirect: RefuseRedirect},
		UserAgent:     Source + "/" + version,
		Version:       version,
	}
}

// CredentialProblem says why cred breaks the CLI's bearer rule, or "" when
// it does not: a credential sent as `Authorization: Bearer <cred>` must be
// printable ASCII (spaces allowed), as every Daytona credential is. A control
// character (a line break or tab left over from a file) or a non-ASCII
// character is refused before any request; Go's HTTP client would send a tab
// or non-ASCII bytes, and fail on a line break as a network error. The answer
// never contains the credential.
func CredentialProblem(cred string) string {
	for i := 0; i < len(cred); i++ {
		switch b := cred[i]; {
		case b >= 0x80:
			return "a non-ASCII character"
		case b < 0x20 || b == 0x7f:
			return "a control character (such as a line break or a tab)"
		}
	}
	return ""
}

// credentialError is the backstop for a bearer no caller checked (one the
// server minted): a usage error naming the problem, never the value.
func credentialError(cred string) error {
	problem := CredentialProblem(cred)
	if problem == "" {
		return nil
	}
	return cerr.Usage("the request credential contains %s; a credential must be printable ASCII", problem).
		WithHint("check --api-key / DAYTONA_API_KEY, or sign in again with `daytona login`")
}

// CheckCredential returns credentialError for c's bearer.
func (c *Client) CheckCredential() error {
	return credentialError(c.Credential)
}

// SetIdentityHeaders stamps the client-identity triple onto req.
func (c *Client) SetIdentityHeaders(req *http.Request) {
	req.Header.Set("User-Agent", c.UserAgent)
	source := c.Source
	if source == "" {
		source = Source
	}
	req.Header.Set("X-Daytona-Source", source)
	req.Header.Set("X-Daytona-SDK-Version", c.Version)
	applyRequestIdentity(req)
}

// WithCredential returns a shallow copy using another bearer.
func (c *Client) WithCredential(cred string) *Client {
	cp := *c
	cp.Credential = cred
	return &cp
}

// WithoutExchange returns a shallow copy that never exchanges or retries its
// credential: a 401 or 403 answer stands.
func (c *Client) WithoutExchange() *Client {
	cp := *c
	cp.OnUnauthorized = nil
	cp.RetryForbidden = false
	return &cp
}

// RearmUnauthorized lets the client consult OnUnauthorized again after its
// next 401 (or 403 with RetryForbidden): for a client used across a long
// command, whose short-lived credential can expire more than once.
func (c *Client) RearmUnauthorized() {
	c.exchanged = false
}

// WithTimeoutAtLeast returns a shallow copy whose requests may run for d, or
// for the client's own timeout when that is longer or unbounded.
func (c *Client) WithTimeoutAtLeast(d time.Duration) *Client {
	cp := *c
	if c.HTTP != nil && c.HTTP.Timeout != 0 && c.HTTP.Timeout < d {
		httpClient := *c.HTTP
		httpClient.Timeout = d
		cp.HTTP = &httpClient
	}
	return &cp
}

// WithBaseURL returns a shallow copy targeting another regional API base URL.
// The base comes from the API (a region's api_base_url, a toolbox proxy URL),
// so a copy whose base ServedURLAllowed refuses sends no request: each one
// fails with ServedURLError.
func (c *Client) WithBaseURL(base string) *Client {
	cp := *c
	cp.ConfiguredURL = c.configuredURL()
	cp.BaseURL = strings.TrimRight(base, "/")
	cp.baseErr = nil
	if !ServedURLAllowed(cp.BaseURL, cp.ConfiguredURL) {
		cp.baseErr = ServedURLError("regional API URL")
	}
	if c.TransportForBase != nil {
		var httpClient http.Client
		if c.HTTP != nil {
			httpClient = *c.HTTP
		}
		httpClient.Transport = c.TransportForBase(cp.BaseURL)
		cp.HTTP = &httpClient
	}
	return &cp
}

func (c *Client) configuredURL() string {
	if c.ConfiguredURL != "" {
		return c.ConfiguredURL
	}
	return c.BaseURL
}

// BaseURLError is the error every request of c fails with before it is
// sent, or nil: a base URL from WithBaseURL that ServedURLAllowed refuses.
func (c *Client) BaseURLError() error {
	return c.baseErr
}

type APIError struct {
	Status  int
	Code    string
	Message string
	Source  string
	TraceID string
	// RetryAfter is the server's Retry-After header, when present. Explicit
	// capacity retries consult the body's hint first, then this header.
	RetryAfter string
	Body       map[string]any
	Method     string
	Path       string
}

// ErrorCode, ErrorSource and ErrorTraceID expose the server's error
// envelope (cerr.Detailed).
func (e *APIError) ErrorCode() string    { return e.Code }
func (e *APIError) ErrorSource() string  { return e.Source }
func (e *APIError) ErrorTraceID() string { return e.TraceID }

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Message)
	if msg == "" && e.Code != "" {
		msg = e.Code
	}
	if msg == "" {
		msg = http.StatusText(e.Status)
	} else if e.Code != "" && e.Code != msg {
		msg = fmt.Sprintf("%s (%s)", msg, e.Code)
	}
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Status, msg)
}

// Do performs a JSON request. `in` (may be nil) is marshalled as the body,
// `out` (may be nil) receives the decoded 2xx body. Non-2xx returns *APIError
// wrapped in a *cerr.Error with the mapped exit code and a hint.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	return c.DoWithHeaders(ctx, method, path, query, nil, in, out)
}

func (c *Client) DoWithHeaders(ctx context.Context, method, path string, query url.Values, headers http.Header, in, out any) error {
	_, err := c.DoReturningHeaders(ctx, method, path, query, headers, in, out)
	return err
}

// DoReturningHeaders is DoWithHeaders that also returns the 2xx response's
// headers (an ETag for a conditional update).
func (c *Client) DoReturningHeaders(ctx context.Context, method, path string, query url.Values, headers http.Header, in, out any) (http.Header, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	resp, err := c.raw(ctx, method, path, query, headers, body, "application/json", false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Header, nil
	}
	if resp.StatusCode == http.StatusNoContent {
		return resp.Header, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return nil, fmt.Errorf("decode %s %s response: %w", method, path, err)
	}
	return resp.Header, nil
}

// Stream performs a request and returns the open response for the caller to
// consume (logs, SSE). The caller closes it. Non-2xx is mapped like Do.
func (c *Client) Stream(ctx context.Context, method, path string, query url.Values, in io.Reader, contentType string) (*http.Response, error) {
	return c.StreamWithHeaders(ctx, method, path, query, nil, in, contentType)
}

// StreamWithHeaders is Stream with extra request headers.
func (c *Client) StreamWithHeaders(ctx context.Context, method, path string, query url.Values, headers http.Header, in io.Reader, contentType string) (*http.Response, error) {
	return c.raw(ctx, method, path, query, headers, in, contentType, false)
}

// StreamNoTimeout is Stream without the HTTP client's overall timeout: for
// long-lived follow streams ONLY (a build's log tail runs as long as the
// build), where the caller's context is the bound. Everything else keeps the
// timeout so a stalled server cannot hang the CLI.
func (c *Client) StreamNoTimeout(ctx context.Context, method, path string, query url.Values, in io.Reader, contentType string) (*http.Response, error) {
	return c.raw(ctx, method, path, query, nil, in, contentType, true)
}

func (c *Client) raw(ctx context.Context, method, path string, query url.Values, headers http.Header, body io.Reader, contentType string, noClientTimeout bool) (*http.Response, error) {
	if c.baseErr != nil {
		return nil, c.baseErr
	}
	if err := c.CheckCredential(); err != nil {
		return nil, err
	}
	u := c.BaseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if body != nil && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	c.SetIdentityHeaders(req)
	if c.Credential != "" {
		req.Header.Set("Authorization", "Bearer "+c.Credential)
	}
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	if c.Debug != nil {
		c.Debug("> %s %s", method, u)
	}
	// Enforced per request, whatever client a caller swapped in.
	httpClient := NoRedirects(c.HTTP)
	if noClientTimeout {
		httpClient.Timeout = 0
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && ue.Timeout() {
			return nil, cerr.Wrap(cerr.ExitTimeout, err, "%s %s: request timed out", method, path)
		}
		if ctx.Err() != nil {
			return nil, cerr.Wrap(cerr.ExitInterrupted, err, "interrupted")
		}
		return nil, cerr.Wrap(cerr.ExitFailure, err, "%s %s: %v", method, path, err).
			WithHint("check the API URL (%s) and your network", c.BaseURL)
	}
	if c.Debug != nil {
		c.Debug("< %d %s", resp.StatusCode, resp.Header.Get("x-daytona-trace-id"))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	if IsRedirect(resp.StatusCode) {
		resp.Body.Close()
		return nil, RedirectError(method, path, resp.StatusCode).
			WithHint("check the API URL (%s)", c.BaseURL)
	}
	rejected := resp.StatusCode == http.StatusUnauthorized || (c.RetryForbidden && resp.StatusCode == http.StatusForbidden)
	if rejected && c.OnUnauthorized != nil && !c.exchanged && c.Credential != "" {
		// One bounded exchange: the caller may know how to turn this
		// credential into one the route admits (a fresh login-minted project
		// key). JSON bodies are *bytes.Reader and rewind for the retry; a
		// streaming body (Stream) cannot be replayed, so only those stay
		// one-shot. The original answer, with the server's error envelope,
		// stands when no replacement is available.
		c.exchanged = true
		original := c.mapError(method, path, resp)
		resp.Body.Close()
		replay := body == nil
		if seeker, ok := body.(io.Seeker); ok && !replay {
			_, serr := seeker.Seek(0, io.SeekStart)
			replay = serr == nil
		}
		if replay {
			if cred, err := c.OnUnauthorized(ctx, c.Credential); err == nil && cred != "" && cred != c.Credential {
				if c.Debug != nil {
					c.Debug("~ %d → retrying once with an exchanged credential", resp.StatusCode)
				}
				c.Credential = cred
				c.RetryForbidden = false // the fresh key is authoritative
				return c.raw(ctx, method, path, query, headers, body, contentType, noClientTimeout)
			}
		}
		return nil, original
	}
	defer resp.Body.Close()
	return nil, c.mapError(method, path, resp)
}

func (c *Client) mapError(method, path string, resp *http.Response) error {
	ae := &APIError{Status: resp.StatusCode, Method: method, Path: path, TraceID: resp.Header.Get("x-daytona-trace-id"), RetryAfter: resp.Header.Get("Retry-After")}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if json.Unmarshal(raw, &ae.Body) == nil {
		if s, ok := ae.Body["code"].(string); ok {
			ae.Code = s
		}
		if s, ok := ae.Body["message"].(string); ok {
			ae.Message = s
		}
		if s, ok := ae.Body["source"].(string); ok {
			ae.Source = s
		}
		if s, ok := ae.Body["trace_id"].(string); ok && ae.TraceID == "" {
			ae.TraceID = s
		}
	} else if len(raw) > 0 {
		ae.Message = strings.TrimSpace(string(raw))
	}
	code := cerr.CodeForStatus(resp.StatusCode)
	if ae.Status == http.StatusTooManyRequests && ae.Code == CodeLimitExceeded {
		// An organization limit requires a configuration or usage change,
		// not a retry, so report a conflict instead of a transient failure.
		code = cerr.ExitConflict
	}
	e := cerr.Wrap(code, ae, "%s", ae.Error())
	e.Hint = hintFor(ae)
	return e
}

// SearchNotServed reports whether a search request failed because the
// deployment does not serve search: 404, or 501 SEARCH_NOT_CONFIGURED.
func SearchNotServed(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.Status == http.StatusNotFound {
		return true
	}
	return apiErr.Status == http.StatusNotImplemented && apiErr.Code == CodeSearchNotConfigured
}
