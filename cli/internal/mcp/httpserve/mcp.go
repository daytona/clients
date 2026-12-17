// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/server"
)

func (h *Handler) serveMCP(w http.ResponseWriter, request *http.Request) {
	received := h.config.Now()
	if request.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if request.ContentLength > 4<<20 {
		http.Error(w, "request body exceeds 4 MiB", http.StatusRequestEntityTooLarge)
		return
	}
	bearer := requestBearer(request)
	if bearer == "" {
		h.metrics.check("unknown", "invalid")
		h.reject(w, &creds.AuthenticationError{Status: http.StatusUnauthorized})
		return
	}
	caller := h.policy.Caller(request)
	options, configurationError := connectionOptions(request.URL.RawQuery)
	ctx := creds.WithClientIdentity(request.Context(), request.UserAgent())
	ctx = creds.WithTokenRedaction(ctx, bearer)
	ctx, _ = withTraces(ctx)
	// Authenticate on the headers alone, before the body: a request without a
	// valid credential makes the server read and hold nothing. Unseen API keys
	// are bounded by the lookup budget (creds/apikey_budget.go).
	authCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	credentials, identity, err := h.auth.Authenticate(authCtx, creds.AuthenticationRequest{
		Bearer: bearer, Project: options.Project, Caller: caller,
	})
	cancel()
	if err != nil {
		var failure *creds.AuthenticationError
		if !errors.As(err, &failure) {
			failure = &creds.AuthenticationError{Status: http.StatusServiceUnavailable}
		}
		h.reject(w, failure)
		return
	}
	// Receive the body before taking any shared slot: waiting on the client
	// then holds only its own address's receipts and body share (admission.go).
	tenant := tenantOf(identity)
	releaseBody, bodyReceived := h.receive(w, request, tenant, caller)
	if !bodyReceived {
		return
	}
	defer releaseBody()
	// The request holds a slot until its response is written, its tool calls
	// included (admission.go, requestSlots).
	if !h.requests.take(tenant) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "server is busy; retry", http.StatusTooManyRequests)
		return
	}
	defer h.requests.release(tenant)
	// Bound protocol decoding, before tool-level admission: 64 requests per
	// process. It never waits on the client.
	releaseAdmission := sync.OnceFunc(func() { <-h.dispatch })
	select {
	case h.dispatch <- struct{}{}:
		defer releaseAdmission()
	default:
		w.Header().Set("Retry-After", "1")
		http.Error(w, "server is busy; retry", http.StatusTooManyRequests)
		return
	}
	switch credentials.Kind() {
	case creds.KindAPIKey:
		if options.Project != "" && options.Project != credentials.Project().ID {
			configurationError = "project must name the API key's own project"
		}
	case creds.KindOAuth, creds.KindProfile:
		// OAuth scope is resolved by the exchange; profiles are not returned by
		// the HTTP authenticator.
	}
	results := &server.ResultReleases{}
	defer results.Close() // The SSE's final event has been written or abandoned.
	opts := server.Options{
		Credentials: credentials, Project: credentials.Project(),
		APIWrites: options.APIWrites, NoAPI: options.NoAPI, Sandbox: options.Sandbox, Transport: server.HTTP,
		State: h.state, Results: results, Pool: h.pool, Limits: h.limits,
		Catalogs: h.catalogs, Workdirs: h.workdirs, APIURL: h.config.APIURL,
		Version: h.config.Version, UserAgent: request.UserAgent(), ConfigurationError: configurationError,
	}
	callerText := "unknown"
	if caller.IsValid() {
		callerText = caller.String()
	}
	subject := callIdentity{
		key: sha256.Sum256([]byte(bearer)), user: identity.ID, client: identity.ClientID,
		caller: callerText, sandbox: options.Sandbox, userAgent: request.UserAgent(), received: received,
	}
	instance := server.New(opts)
	if h.analytics != nil {
		instance.AddReceivingMiddleware(h.analytics.middleware(identity, options))
	}
	instance.AddReceivingMiddleware(h.observer.middleware(subject))
	instance.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			// Receiving middleware runs after decoding. Tool execution and
			// connection setup are governed by their own admission/deadlines.
			releaseAdmission()
			return next(ctx, method, request)
		}
	})
	// Outermost, so a panic in the middleware above is answered too.
	instance.AddReceivingMiddleware(server.Recover)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return instance },
		&mcp.StreamableHTTPOptions{
			Stateless: true, PropagateRequestCancellation: true,
			DisableLocalhostProtection: true, JSONResponse: false, MaxRequestBodyBytes: 4 << 20,
		})
	handler.ServeHTTP(w, request.WithContext(ctx))
}

func requestBearer(request *http.Request) string {
	headers := request.Header.Values("Authorization")
	if len(headers) != 1 || len(headers[0]) > 16<<10 {
		return ""
	}
	scheme, token, ok := strings.Cut(headers[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return ""
	}
	for _, r := range token {
		if r <= 32 || r >= 127 || r == ',' {
			return ""
		}
	}
	return token
}

func connectionOptions(raw string) (ConnectionOptions, string) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return ConnectionOptions{}, "malformed connection query"
	}
	options, err := ParseQuery(query)
	if err != nil {
		return ConnectionOptions{}, err.Error()
	}
	return options, ""
}

func (h *Handler) reject(w http.ResponseWriter, failure *creds.AuthenticationError) {
	switch {
	case failure.CallerUnknown():
		// The request's own fault, not an outage: no alert.
		h.config.Logger.Warn("mcp caller address unknown", slog.Int("status", failure.Status))
	case failure.Status == http.StatusServiceUnavailable:
		h.config.Logger.Error("mcp authentication unavailable", slog.Int("status", failure.Status))
	}
	if failure.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", h.challenge)
	}
	if failure.InsufficientScope() && h.stepUp != "" {
		w.Header().Set("WWW-Authenticate", h.stepUp)
		http.Error(w, failure.Error(), failure.Status)
		return
	}
	if failure.RetryAfter != "" {
		w.Header().Set("Retry-After", failure.RetryAfter)
	}
	http.Error(w, http.StatusText(failure.Status), failure.Status)
}

// receive reads the whole request body, at most 4 MiB, under one of the
// caller's receipts and within the body budgets, and hands it on in memory.
// release refunds the body's bytes when the request ends. It answers the
// request itself and reports false when the body cannot be received. Memory
// follows the bytes that arrive, never a declared Content-Length.
func (h *Handler) receive(w http.ResponseWriter, request *http.Request, tenant string, caller netip.Addr) (release func(), received bool) {
	charge, admitted := h.receipts.acquire(request.Context(), tenant, caller)
	if !admitted {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "server is busy; retry", http.StatusTooManyRequests)
		return nil, false
	}
	body, err := readBody(http.MaxBytesReader(w, request.Body, 4<<20), request.ContentLength, charge)
	charge.endReceipt()
	if err != nil {
		charge.release()
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			http.Error(w, "request body exceeds 4 MiB", http.StatusRequestEntityTooLarge)
		case errors.Is(err, errBodyBudget):
			w.Header().Set("Retry-After", "1")
			http.Error(w, "server is busy; retry", http.StatusTooManyRequests)
		default:
			http.Error(w, "request body could not be read", http.StatusBadRequest)
		}
		return nil, false
	}
	values := body.values(requestValueLimit)
	if values > requestValueLimit {
		charge.release()
		http.Error(w, fmt.Sprintf("request body holds more than %d JSON values", requestValueLimit), http.StatusRequestEntityTooLarge)
		return nil, false
	}
	if err := charge.take(int64(values) * bodyBytesPerValue); err != nil {
		charge.release()
		w.Header().Set("Retry-After", "1")
		http.Error(w, "server is busy; retry", http.StatusTooManyRequests)
		return nil, false
	}
	request.Body, request.ContentLength = body, body.size
	return charge.release, true
}

// tenantOf is the platform organization a verified credential's project
// resolves to, which holds no more than half of the server's receipts, body
// memory and requests. A credential whose project is not resolved (a refused
// sign-in, which gets only that refusal) is in unresolvedTenant.
func tenantOf(identity creds.LogIdentity) string {
	if identity.OrgID != "" {
		return "org:" + identity.OrgID
	}
	return unresolvedTenant
}
