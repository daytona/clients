// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"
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
	// Bound authentication plus protocol decoding, before tool-level admission:
	// 64 requests per process, 8 of them per credential. Unknown-length bodies
	// are still capped by the SDK's MaxBytesReader.
	key := sha256.Sum256([]byte(bearer))
	releaseCredential, admitted := h.admission.acquire(request.Context(), key)
	if !admitted {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "server is busy; retry", http.StatusTooManyRequests)
		return
	}
	releaseAdmission := sync.OnceFunc(func() { <-h.dispatch; releaseCredential() })
	select {
	case h.dispatch <- struct{}{}:
		defer releaseAdmission()
	default:
		releaseCredential()
		w.Header().Set("Retry-After", "1")
		http.Error(w, "server is busy; retry", http.StatusTooManyRequests)
		return
	}
	options, configurationError := connectionOptions(request.URL.RawQuery)
	caller := h.policy.Caller(request)
	ctx := creds.WithClientIdentity(request.Context(), request.UserAgent())
	ctx = creds.WithTokenRedaction(ctx, bearer)
	ctx, _ = withTraces(ctx)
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
		APIWrites: options.APIWrites, Sandbox: options.Sandbox, Transport: server.HTTP,
		State: h.state, Results: results, Pool: h.pool, Limits: h.limits,
		Catalogs: h.catalogs, Workdirs: h.workdirs, APIURL: h.config.APIURL,
		Version: h.config.Version, UserAgent: request.UserAgent(), ConfigurationError: configurationError,
	}
	callerText := "unknown"
	if caller.IsValid() {
		callerText = caller.String()
	}
	subject := callIdentity{
		key: key, user: identity.ID, client: identity.ClientID,
		caller: callerText, sandbox: options.Sandbox, userAgent: request.UserAgent(), received: received,
	}
	instance := server.New(opts)
	instance.AddReceivingMiddleware(h.observer.middleware(subject))
	instance.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			// Receiving middleware runs after decoding. Tool execution and
			// connection setup are governed by their own admission/deadlines.
			releaseAdmission()
			return next(ctx, method, request)
		}
	})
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
	if failure.Status == http.StatusServiceUnavailable {
		h.config.Logger.Error("mcp authentication unavailable", slog.Int("status", failure.Status))
	}
	if failure.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", h.challenge)
	}
	if failure.RetryAfter != "" {
		w.Header().Set("Retry-After", failure.RetryAfter)
	}
	http.Error(w, http.StatusText(failure.Status), failure.Status)
}
