// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package httpserve hosts the stateless Daytona MCP with per-request credentials.
package httpserve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtools"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/relay"
	"github.com/daytona/clients/cli/internal/mcp/toolbox"
	"github.com/daytona/clients/cli/internal/mcp/tools"
	"github.com/daytona/clients/cli/internal/workload"
)

// Handler owns the process-wide caches and pools. Close it after requests drain.
type Handler struct {
	config    Config
	mux       *http.ServeMux
	policy    *Policy
	auth      *creds.Authenticator
	metrics   *Metrics
	observer  *callObserver
	analytics *analytics
	state     *sandboxtools.State
	pool      *toolbox.Pool
	transport http.RoundTripper
	limits    *creds.Cache[string, int64]
	catalogs  *creds.Cache[string, *workload.CatalogCache]
	workdirs  *creds.Cache[string, tools.WorkingDirectory]
	challenge string
	// stepUp is the 403 challenge for a connection without the required
	// scope; empty when the scope is not advertised.
	stepUp   string
	dispatch chan struct{}
	receipts callerReceipts
	requests requestSlots
	close    sync.Once
}

func New(ctx context.Context, config Config) (*Handler, error) {
	if config.Policy.Listen == "" {
		config.Policy.Listen = "127.0.0.1:8080"
	}
	if config.Sandbox != nil {
		return newSandbox(ctx, config)
	}
	resource, err := resourceURL(config.Policy)
	if err != nil {
		return nil, fmt.Errorf("%w: --public-url must be an HTTP(S) /mcp URL without query or credentials", err)
	}
	policy, err := NewPolicy(config.Policy)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(config.APIURL)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" ||
		base.Fragment != "" || (base.Scheme != "https" && base.Scheme != "http") {
		return nil, fmt.Errorf("%w: API URL", ErrConfiguration)
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Logger == nil {
		config.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	if config.OAuth.AdvertiseScope && config.OAuth.Issuer == "" {
		return nil, fmt.Errorf("%w: DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE requires hosted OAuth", ErrConfiguration)
	}
	if config.OAuth.Issuer != "" && config.RelaySecret == "" {
		return nil, fmt.Errorf("%w: hosted OAuth requires DAYTONA_MCP_RELAY_SECRET", ErrConfiguration)
	}
	if !validAppsChallenge(config.OpenAIAppsChallenge) {
		return nil, fmt.Errorf("%w: DAYTONA_MCP_OPENAI_APPS_CHALLENGE must be at most %d printable ASCII characters without spaces",
			ErrConfiguration, maxAppsChallenge)
	}
	transport := config.Transport
	if transport == nil {
		transport = newHTTPTransport()
	}
	metrics := newMetrics()
	factory := apiTransportFactory{base: transport, secret: config.RelaySecret, now: config.Now}
	// Fail startup on malformed configured secrets or API bases, not on the
	// first user's request. Regional constructor errors fail closed on use.
	if config.RelaySecret != "" {
		if _, err := relay.NewTransport(transport, relay.Config{SecretHex: config.RelaySecret, APIBaseURLs: []string{config.APIURL}}); err != nil {
			return nil, err
		}
	}
	auth, err := creds.NewAuthenticator(creds.AuthenticatorOptions{
		APIBase: config.APIURL, OAuthIssuer: config.OAuth.Issuer, OAuthClientID: config.OAuth.ClientID,
		OAuthClientSecret: config.OAuth.ClientSecret, APIResource: config.OAuth.APIResource,
		MCPAudience: resource, RequiredScope: requiredScope(config.OAuth), APITransport: factory.forBase, OAuthTransport: transport, Now: config.Now,
		ObserveCache: metrics.cache,
		ObserveAuth: func(kind creds.Kind, outcome string) {
			label := string(kind)
			if label == "" {
				label = "unknown"
			}
			metrics.check(label, outcome)
		},
	})
	if err != nil {
		return nil, err
	}
	recorder, err := newAnalytics(config.Analytics, config.Version, config.Logger)
	if err != nil {
		return nil, err
	}
	h := &Handler{
		config: config, mux: http.NewServeMux(), policy: policy, auth: auth, analytics: recorder,
		metrics: metrics, transport: transport, dispatch: make(chan struct{}, 64),
		state: sandboxtools.NewState(sandboxtools.StateConfig{Now: config.Now, Logger: config.Logger}),
		pool: toolbox.NewPool(ctx, toolbox.Config{
			APIURL: config.APIURL, Version: config.Version,
			AllowPrivateDial: config.AllowPrivateDial,
			WrapTransport: func(next http.RoundTripper) http.RoundTripper {
				return TraceTransport{Base: next}
			},
		}),
		limits:   creds.NewCache[string, int64](10000),
		catalogs: creds.NewCache[string, *workload.CatalogCache](10000),
		workdirs: creds.NewCache[string, tools.WorkingDirectory](10000),
	}
	h.observer = &callObserver{active: make(map[[32]byte]int), metrics: metrics, logger: config.Logger, now: config.Now}
	h.challenge = "Bearer"
	if config.OAuth.Issuer != "" {
		metadataURL := strings.TrimSuffix(resource, "/mcp") + "/.well-known/oauth-protected-resource/mcp"
		h.challenge = fmt.Sprintf(`Bearer resource_metadata="%s"`, metadataURL)
		if config.OAuth.AdvertiseScope {
			scope := strings.Join(advertisedScopes, " ")
			h.challenge += fmt.Sprintf(`, scope="%s"`, scope)
			// The challenge keeps offline_access beside the missing scope:
			// clients may request exactly the challenged scopes, and
			// dropping it would cost the new token its refresh token.
			h.stepUp = fmt.Sprintf(`Bearer error="insufficient_scope", scope="%s", resource_metadata="%s", error_description="%s"`,
				scope, metadataURL, creds.InsufficientScopeMessage)
		}
	}
	h.mount(resource)
	return h, nil
}

func (h *Handler) mount(resource string) {
	h.mux.Handle("/mcp", h.policy.Wrap(http.HandlerFunc(h.serveMCP)))
	issuers := []string{}
	if h.config.OAuth.Issuer != "" {
		issuers = append(issuers, h.config.OAuth.Issuer)
		metadata := &metadataCache{
			issuer: h.config.OAuth.Issuer, now: h.config.Now, observe: h.metrics.cache, logger: h.config.Logger,
			client: &http.Client{
				Transport: h.transport, Timeout: 10 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
		}
		h.mux.Handle("GET /.well-known/oauth-authorization-server", h.policy.Wrap(metadata))
	}
	document := protectedResource{
		Resource: resource, AuthorizationServers: issuers,
		BearerMethods: []string{"header"}, Name: "Daytona", Documentation: resourceDocumentation,
	}
	if h.config.OAuth.AdvertiseScope {
		document.ScopesSupported = advertisedScopes
	}
	metadata := h.policy.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		if err := json.NewEncoder(w).Encode(document); err != nil {
			return
		}
	}))
	h.mux.Handle("GET /.well-known/oauth-protected-resource/mcp", metadata)
	h.mux.Handle("GET /.well-known/oauth-protected-resource", metadata)
	if token := h.config.OpenAIAppsChallenge; token != "" {
		h.mux.Handle("GET /.well-known/openai-apps-challenge", h.policy.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.WriteString(w, token)
		})))
	}
	h.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h.mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !h.auth.Ready() {
			http.Error(w, "authorization keys are not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	h.mux.ServeHTTP(w, request)
}

func (h *Handler) Close() {
	h.close.Do(func() {
		h.analytics.close()
		h.state.Close()
		h.pool.CloseIdleConnections()
		if closer, ok := h.transport.(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
	})
}

func (h *Handler) warmup(ctx context.Context) {
	if h.config.Sandbox != nil {
		h.sandboxWarmup(ctx)
		return
	}
	if h.config.OAuth.Issuer == "" {
		return
	}
	for {
		if err := h.auth.Warmup(ctx); err != nil && ctx.Err() == nil {
			h.config.Logger.ErrorContext(ctx, "mcp authorization keys unavailable")
		}
		if ctx.Err() != nil {
			return
		}
		// Warmup reuses fresh keys; keep checking so idle instances refresh at TTL.
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// requiredScope is the scope hosted OAuth connections are asked to authorize
// again for, once it is advertised.
func requiredScope(oauth OAuthConfig) string {
	if oauth.AdvertiseScope {
		return SandboxAccessScope
	}
	return ""
}
