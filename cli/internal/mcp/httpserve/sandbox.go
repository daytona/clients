// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/sandboxtoken"
	"github.com/daytona/clients/cli/internal/mcp/server"
	"github.com/daytona/clients/cli/internal/mcp/toolbox"
)

// SandboxConfig turns the server into the Sandbox MCP: it serves
// `/toolbox/{id}/mcp` for sandbox access tokens, beside a toolbox proxy, and
// nothing of the Daytona MCP. Each request's token is verified, then
// forwarded to the proxy's toolbox routes, which enforce its scope.
type SandboxConfig struct {
	Verifier *sandboxtoken.Verifier
	// Upstreams maps a request's Host (lowercase, without port) to the base
	// URL of the toolbox proxy that serves it; the empty key is the default.
	Upstreams map[string]*url.URL
}

var (
	sandboxIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)
	hostPattern      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
)

// ParseUpstream parses one `[host=]URL` setting.
func ParseUpstream(value string) (host string, base *url.URL, err error) {
	raw := value
	if before, after, found := strings.Cut(value, "="); found && !strings.Contains(before, "://") {
		// Normalized as requests are routed: lowercase, no trailing dot.
		host, raw = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(before)), "."), strings.TrimSpace(after)
		if len(host) > 253 || !hostPattern.MatchString(host) {
			return "", nil, &ConfigurationError{"toolbox-upstream", "host must be a DNS host name"}
		}
	}
	base, err = url.Parse(raw)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" ||
		strings.Trim(base.Path, "/") != "" || (base.Scheme != "http" && base.Scheme != "https") {
		return "", nil, &ConfigurationError{"toolbox-upstream", "must be [host=]http(s)://host[:port] without a path"}
	}
	base.Path = ""
	return host, base, nil
}

func newSandbox(ctx context.Context, config Config) (*Handler, error) {
	sandbox := config.Sandbox
	if sandbox.Verifier == nil || len(sandbox.Upstreams) == 0 {
		return nil, fmt.Errorf("%w: the Sandbox MCP needs a sandbox-token verifier and a toolbox upstream", ErrConfiguration)
	}
	if set := hostedSettingsSet(config); len(set) > 0 {
		return nil, fmt.Errorf("%w: the Sandbox MCP takes no %s", ErrConfiguration, strings.Join(set, ", "))
	}
	policy, err := NewPolicy(config.Policy)
	if err != nil {
		return nil, err
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Logger == nil {
		config.Logger = slog.New(slog.DiscardHandler)
	}
	transport := config.Transport
	if transport == nil {
		transport = newHTTPTransport()
	}
	metrics := newMetrics()
	h := &Handler{
		config: config, mux: http.NewServeMux(), policy: policy, metrics: metrics, transport: transport,
		dispatch: make(chan struct{}, 64),
		state:    sandboxtools.NewState(sandboxtools.StateConfig{Now: config.Now, Logger: config.Logger}),
		pool: toolbox.NewPool(ctx, toolbox.Config{
			Version: config.Version, AllowPrivateDial: config.AllowPrivateDial,
			WrapTransport: func(next http.RoundTripper) http.RoundTripper { return TraceTransport{Base: next} },
		}),
	}
	h.observer = &callObserver{active: make(map[[32]byte]int), metrics: metrics, logger: config.Logger, now: config.Now}
	h.mux.HandleFunc("/toolbox/{id}/mcp", h.serveSandbox)
	h.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h.mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !sandbox.Verifier.Ready() {
			http.Error(w, "sandbox token keys are not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return h, nil
}

// sandboxWarmup keeps the key set fetched, so readiness reflects it.
func (h *Handler) sandboxWarmup(ctx context.Context) {
	for {
		if err := h.config.Sandbox.Verifier.Warmup(ctx); err != nil && ctx.Err() == nil {
			h.config.Logger.ErrorContext(ctx, "sandbox token keys unavailable")
		}
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (h *Handler) upstreamFor(host string) *url.URL {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	upstreams := h.config.Sandbox.Upstreams
	if base, ok := upstreams[strings.ToLower(strings.TrimSuffix(host, "."))]; ok {
		return base
	}
	return upstreams[""]
}

func sandboxError(w http.ResponseWriter, status int, message string) {
	http.Error(w, message, status)
}

func (h *Handler) serveSandbox(w http.ResponseWriter, request *http.Request) {
	received := h.config.Now()
	header := w.Header()
	header.Set("Content-Security-Policy", "sandbox")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", "private, no-store")
	upstream := h.upstreamFor(request.Host)
	if upstream == nil {
		sandboxError(w, http.StatusNotFound, "not found")
		return
	}
	if _, present := request.Header["Origin"]; present {
		sandboxError(w, http.StatusForbidden, "Sandbox MCP does not accept browser requests")
		return
	}
	if request.Method != http.MethodPost {
		header.Set("Allow", http.MethodPost)
		sandboxError(w, http.StatusMethodNotAllowed, "Sandbox MCP accepts POST requests only")
		return
	}
	if request.URL.RawQuery != "" || request.URL.ForceQuery {
		sandboxError(w, http.StatusBadRequest, "Sandbox MCP does not accept query parameters")
		return
	}
	if request.ContentLength > 4<<20 {
		sandboxError(w, http.StatusRequestEntityTooLarge, "request body exceeds 4 MiB")
		return
	}
	id := request.PathValue("id")
	if !sandboxIDPattern.MatchString(id) {
		sandboxError(w, http.StatusNotFound, "not found")
		return
	}
	bearer := requestBearer(request)
	if bearer == "" || !sandboxtoken.Shaped(bearer) {
		h.refuseSandbox(w, http.StatusUnauthorized)
		return
	}
	// Verify on the headers alone, before the body: a request without a
	// valid token makes the server read and hold nothing.
	verifyCtx, cancel := context.WithTimeout(request.Context(), 10*time.Second)
	claims, err := h.config.Sandbox.Verifier.Verify(verifyCtx, bearer)
	cancel()
	switch {
	case errors.Is(err, sandboxtoken.ErrInvalid):
		h.refuseSandbox(w, http.StatusUnauthorized)
		return
	case err != nil:
		h.refuseSandbox(w, http.StatusServiceUnavailable)
		return
	}
	// The token must name the sandbox in the path, as the proxy requires on
	// every route; refuse a mismatch here, before reading anything.
	if want, ok := sandboxtoken.SandboxUUID(id); !ok || want != claims.Subject {
		h.refuseSandbox(w, http.StatusUnauthorized)
		return
	}
	h.metrics.check("sandbox_token", "valid")
	tenant := "org:" + claims.OrgID
	caller := h.policy.Caller(request)
	releaseBody, bodyReceived := h.receive(w, request, tenant, caller)
	if !bodyReceived {
		return
	}
	defer releaseBody()
	if !h.requests.take(tenant) {
		header.Set("Retry-After", "1")
		sandboxError(w, http.StatusTooManyRequests, "server is busy; retry")
		return
	}
	defer h.requests.release(tenant)
	releaseAdmission := sync.OnceFunc(func() { <-h.dispatch })
	select {
	case h.dispatch <- struct{}{}:
		defer releaseAdmission()
	default:
		header.Set("Retry-After", "1")
		sandboxError(w, http.StatusTooManyRequests, "server is busy; retry")
		return
	}
	daemon, err := h.pool.Daemon(creds.SandboxAccess{
		URL: upstream.String() + "/toolbox/" + url.PathEscape(id), Token: bearer, ExpiresAt: claims.Expires,
	})
	if err != nil {
		sandboxError(w, http.StatusInternalServerError, "Sandbox MCP is misconfigured")
		return
	}
	// The proxy's toolbox routes have no quiet read of the sandbox's info,
	// so the instructions name no OS and, without that read, say only calls
	// count as activity (the safe reading of an unknown process hold).
	// The state is keyed by the verified sandbox UUID and this host's proxy,
	// so every spelling of the path ID shares one entry.
	env := sandboxtools.Env{
		SandboxID: claims.Subject, Route: upstream.String(), Daemon: daemon, OS: sandboxtools.OSUnknown, Hold: sandboxtools.HoldUnknown, CredentialExpiry: claims.Expires,
		Grant: sandboxtools.Grant{Exec: claims.Allows("toolbox:exec"), FS: claims.Allows("toolbox:fs")},
	}
	ctx := creds.WithClientIdentity(request.Context(), request.UserAgent())
	ctx = creds.WithTokenRedaction(ctx, bearer)
	ctx, _ = withTraces(ctx)
	results := &server.ResultReleases{}
	defer results.Close() // The SSE's final event has been written or abandoned.
	instance, err := h.sandboxServer(env, results)
	if err != nil {
		sandboxError(w, http.StatusInternalServerError, "Sandbox MCP is misconfigured")
		return
	}
	callerText := "unknown"
	if caller.IsValid() {
		callerText = caller.String()
	}
	instance.AddReceivingMiddleware(h.observer.middleware(callIdentity{
		key: sha256.Sum256([]byte(bearer)), user: claims.ProjectID, caller: callerText, sandbox: id,
		userAgent: request.UserAgent(), received: received,
	}))
	instance.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			releaseAdmission()
			return next(ctx, method, request)
		}
	})
	instance.AddReceivingMiddleware(server.Recover)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return instance },
		&mcp.StreamableHTTPOptions{
			Stateless: true, PropagateRequestCancellation: true,
			DisableLocalhostProtection: true, JSONResponse: false, MaxRequestBodyBytes: 4 << 20,
		})
	handler.ServeHTTP(w, request.WithContext(ctx))
}

func (h *Handler) refuseSandbox(w http.ResponseWriter, status int) {
	if status == http.StatusUnauthorized {
		h.metrics.check("sandbox_token", "invalid")
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		sandboxError(w, status, "Sandbox MCP requires a sandbox access token in Authorization: Bearer")
		return
	}
	h.metrics.check("sandbox_token", "unavailable")
	h.config.Logger.Error("sandbox token verification unavailable")
	sandboxError(w, status, "Sandbox MCP cannot verify sandbox tokens; retry shortly")
}

// sandboxServer is one request's MCP server: the eight sandbox tools for env,
// listed as env's grant allows, with instructions for that sandbox.
func (h *Handler) sandboxServer(env sandboxtools.Env, results *server.ResultReleases) (*mcp.Server, error) {
	instance := mcp.NewServer(&mcp.Implementation{Name: "Daytona Sandbox", Version: h.config.Version}, &mcp.ServerOptions{
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) { c.CacheScope, c.TTLMs = "private", 60000 },
	})
	call := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if needs := sandboxtools.ToolNeeds(req.Params.Name); needs.Exec && !env.Grant.Exec || needs.FS && !env.Grant.FS {
			return &mcp.CallToolResult{IsError: true, Meta: mcp.Meta{"com.daytona/error_code": "FORBIDDEN"},
				Content: []mcp.Content{&mcp.TextContent{Text: "FORBIDDEN: this sandbox token does not grant " + req.Params.Name}}}, nil
		}
		result := sandboxtools.Run(ctx, h.state, env, req.Params.Name, req.Params.Arguments, sandboxtools.ProgressFor(req, nil))
		// The transport owns the result's buffers until its reply is written.
		results.Hold(req.ID, result.Release)
		return result.Tool, nil
	}
	if err := sandboxtools.Register(instance, call, false); err != nil {
		return nil, err
	}
	instance.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err != nil {
				return nil, err
			}
			switch value := result.(type) {
			case *mcp.CallToolResult:
				// The Daytona MCP's scrubbing, on every result, failed or not.
				if value != nil {
					server.RedactResult(ctx, value)
				}
			case *mcp.ListToolsResult:
				// Never mutate the SDK's definitions slice.
				filtered := make([]*mcp.Tool, 0, len(value.Tools))
				for _, tool := range value.Tools {
					needs := sandboxtools.ToolNeeds(tool.Name)
					if (!needs.Exec || env.Grant.Exec) && (!needs.FS || env.Grant.FS) {
						filtered = append(filtered, tool)
					}
				}
				value.Tools = filtered
			case *mcp.InitializeResult:
				value.Instructions = sandboxtools.Instructions(sandboxtools.InputsFor(ctx, h.state, env))
			case *mcp.DiscoverResult:
				value.Instructions = sandboxtools.Instructions(sandboxtools.InputsFor(ctx, h.state, env))
			}
			return result, nil
		}
	})
	return instance, nil
}

// hostedSettingsSet names the Daytona MCP's hosted settings present in a
// Sandbox MCP configuration.
func hostedSettingsSet(config Config) []string {
	var set []string
	for _, setting := range []struct {
		name    string
		present bool
	}{
		{"DAYTONA_MCP_OAUTH_ISSUER", config.OAuth.Issuer != ""},
		{"DAYTONA_MCP_OAUTH_CLIENT_ID", config.OAuth.ClientID != ""},
		{"DAYTONA_MCP_OAUTH_CLIENT_SECRET", config.OAuth.ClientSecret != ""},
		{"DAYTONA_MCP_API_RESOURCE", config.OAuth.APIResource != ""},
		{"DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE", config.OAuth.AdvertiseScope},
		{"DAYTONA_MCP_RELAY_SECRET", config.RelaySecret != ""},
		{"DAYTONA_MCP_POSTHOG_TOKEN", config.Analytics.Token != ""},
		{"DAYTONA_MCP_POSTHOG_HOST", config.Analytics.Host != ""},
		{"DAYTONA_MCP_OPENAI_APPS_CHALLENGE", config.OpenAIAppsChallenge != ""},
	} {
		if setting.present {
			set = append(set, setting.name)
		}
	}
	return set
}
