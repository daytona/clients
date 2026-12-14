// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/api"
)

// AuthenticatorOptions configures one process's hosted credential authority.
// Transports and observers must be safe for concurrent calls. APITransport
// returns a transport scoped to base, including its relay signer.
type AuthenticatorOptions struct {
	APIBase           string
	OAuthIssuer       string
	OAuthClientID     string
	OAuthClientSecret string
	APIResource       string
	MCPAudience       string
	// RequiredScope, when set, is the scope the platform requires on hosted
	// OAuth tokens. A token without it whose exchange the platform refuses
	// is answered with insufficient_scope, so the client asks the user to
	// authorize it again.
	RequiredScope  string
	APITransport   func(base string) http.RoundTripper
	OAuthTransport http.RoundTripper
	Now            func() time.Time
	ObserveCache   func(name string, hit bool)
	ObserveAuth    func(kind Kind, outcome string)
}

// LogIdentity contains only identifiers obtained from verified credentials.
type LogIdentity struct {
	Kind      Kind
	ID        string
	ClientID  string
	OrgID     string
	ProjectID string
}

// AuthenticationRequest is the inbound request's authorization context.
type AuthenticationRequest struct {
	Bearer  string
	Project string
	Caller  netip.Addr
}

// AuthenticationError describes HTTP admission failure without disclosing tokens.
type AuthenticationError struct {
	Status            int
	RetryAfter        string
	message           string
	callerUnknown     bool
	insufficientScope bool
}

func (e *AuthenticationError) Error() string { return e.message }

// CallerUnknown reports a 503 caused by the request rather than an outage: it
// named no usable caller address, such as a trusted proxy's request without a
// forwarded hop.
func (e *AuthenticationError) CallerUnknown() bool { return e.callerUnknown }

// InsufficientScope reports a 403 whose remedy is authorizing the client
// again for the required scope.
func (e *AuthenticationError) InsufficientScope() bool { return e.insufficientScope }

// InsufficientScopeMessage is the text a client shows when its connection
// lacks the required scope.
const InsufficientScopeMessage = "This connection was not granted access to Daytona sandboxes. Reconnect it in your MCP client and approve the requested access."

func insufficientScope() *AuthenticationError {
	return &AuthenticationError{Status: http.StatusForbidden, message: InsufficientScopeMessage, insufficientScope: true}
}

func callerUnknown() *AuthenticationError {
	return &AuthenticationError{Status: http.StatusServiceUnavailable, message: "the caller's address is unknown", callerUnknown: true}
}

// Unwrap preserves the existing MCP tool renderer's typed status handling when
// a credential expires or is revoked during an admitted request.
func (e *AuthenticationError) Unwrap() error {
	code := "SERVICE_UNAVAILABLE"
	switch e.Status {
	case http.StatusUnauthorized:
		code = "UNAUTHORIZED"
	case http.StatusTooManyRequests:
		code = "RATE_LIMITED"
	case http.StatusForbidden:
		code = "FORBIDDEN"
	}
	return &api.APIError{Status: e.Status, Code: code, Message: e.message, RetryAfter: e.RetryAfter}
}

func invalidBearer() error {
	return &AuthenticationError{Status: http.StatusUnauthorized, message: "credential rejected"}
}

func authUnavailable() error {
	return &AuthenticationError{Status: http.StatusServiceUnavailable, message: "authentication service unavailable"}
}

func authLimited(retry string) error {
	return &AuthenticationError{Status: http.StatusTooManyRequests, RetryAfter: retryAfterValue(retry), message: "authentication lookup rate exceeded"}
}

// retryAfterValue passes on an upstream Retry-After only in the header's own
// forms, a delay in whole seconds or an HTTP date, so nothing else an upstream
// sends there reaches the caller; any other value becomes one second.
func retryAfterValue(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Trim(raw, "0123456789") == "" {
		// Leading zeros carry no value; a delay of more than ten digits is
		// no usable hint.
		if digits := strings.TrimLeft(raw, "0"); len(digits) <= 10 {
			return max(digits, "0")
		}
		return "1"
	}
	if date, err := http.ParseTime(raw); err == nil {
		return date.UTC().Format(http.TimeFormat)
	}
	return "1"
}

var errAuthConfig = errors.New("invalid hosted authentication configuration")

// Authenticator owns bounded process-wide caches; construct one per listener service.
type Authenticator struct {
	options   AuthenticatorOptions
	keys      *apiKeyChecks
	oauth     *oauthAuthority
	sandboxes *hostedSandboxes
}

func NewAuthenticator(options AuthenticatorOptions) (*Authenticator, error) {
	if !apiURL(options.APIBase) {
		return nil, errAuthConfig
	}
	options.APIBase = strings.TrimRight(options.APIBase, "/")
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.APITransport == nil {
		options.APITransport = func(string) http.RoundTripper { return http.DefaultTransport }
	}
	if options.OAuthTransport == nil {
		options.OAuthTransport = http.DefaultTransport
	}
	a := &Authenticator{options: options}
	a.keys = newAPIKeyChecks(a)
	a.sandboxes = newHostedSandboxes(a)
	configured := options.OAuthIssuer != "" || options.OAuthClientID != "" || options.OAuthClientSecret != "" || options.APIResource != ""
	if configured {
		if !authURL(options.OAuthIssuer) || !apiURL(options.APIResource) || !apiURL(options.MCPAudience) ||
			options.OAuthClientID == "" || options.OAuthClientSecret == "" {
			return nil, errAuthConfig
		}
		a.oauth = newOAuthAuthority(a)
	}
	return a, nil
}

func authURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !validAuthority(u) || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	addr, err := netip.ParseAddr(u.Hostname())
	return u.Scheme == "http" && (u.Hostname() == "localhost" || err == nil && addr.IsLoopback())
}

// Explicit API destinations retain the CLI's support for self-hosted HTTP.
func apiURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && validAuthority(u) &&
		u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func validAuthority(u *url.URL) bool {
	if u.Hostname() == "" {
		return false
	}
	if u.Port() == "" {
		return !strings.HasSuffix(u.Host, ":")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port > 0
}

// Authenticate classifies a request's bearer. API keys ignore the requested
// project; the HTTP front end reports mismatches as configuration errors.
func (a *Authenticator) Authenticate(ctx context.Context, request AuthenticationRequest) (credential Credentials, identity LogIdentity, err error) {
	var kind Kind
	defer func() {
		if a.options.ObserveAuth == nil {
			return
		}
		outcome := "valid"
		var failure *AuthenticationError
		if err != nil {
			outcome = "unavailable"
			if errors.As(err, &failure) {
				switch failure.Status {
				case http.StatusUnauthorized:
					outcome = "invalid"
				case http.StatusTooManyRequests:
					outcome = "limited"
				case http.StatusForbidden:
					outcome = "insufficient_scope"
				}
			}
		}
		a.options.ObserveAuth(kind, outcome)
	}()
	switch {
	case strings.HasPrefix(request.Bearer, "dtn_") || strings.HasPrefix(request.Bearer, "dtn1_"):
		kind = KindAPIKey
		return a.authenticateKey(ctx, request.Bearer, request.Caller)
	case a.oauth != nil && len(request.Bearer) <= 32<<10 && strings.Count(request.Bearer, ".") == 2:
		kind = KindOAuth
		return a.authenticateOAuth(ctx, request.Bearer, request.Project)
	default:
		return nil, LogIdentity{}, invalidBearer()
	}
}

// Warmup fetches the initial AuthKit JWKS. It is safe to retry after failure.
func (a *Authenticator) Warmup(ctx context.Context) error {
	if a.oauth == nil {
		return nil
	}
	return a.oauth.jwks.warmup(ctx)
}

func (a *Authenticator) Ready() bool {
	return a.oauth == nil || a.oauth.jwks.ready()
}

func (a *Authenticator) observe(name string, hit bool) {
	if a.options.ObserveCache != nil {
		a.options.ObserveCache(name, hit)
	}
}

func authCache[K comparable, V any](a *Authenticator, capacity int) *Cache[K, V] {
	cache := NewCache[K, V](capacity)
	cache.now = a.options.Now
	return cache
}
