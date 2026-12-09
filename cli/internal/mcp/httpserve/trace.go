// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/daytona/clients/cli/internal/mcp/creds"
)

type traceKey struct{}

type callTraces struct {
	mu  sync.Mutex
	ids []string
}

func (c *callTraces) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.ids)
}

// TraceTransport collects response trace IDs without retaining headers or bodies.
// The collector belongs to one tool call, including that call's retries.
type TraceTransport struct{ Base http.RoundTripper }

func (t TraceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.Base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	collector, ok := req.Context().Value(traceKey{}).(*callTraces)
	if !ok {
		return response, nil
	}
	id := response.Header.Get("X-Daytona-Trace-ID")
	if !safeTraceID(id) || holdsCredential(req, id) {
		return response, nil
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if len(collector.ids) < 64 && !slices.Contains(collector.ids, id) {
		collector.ids = append(collector.ids, id)
	}
	return response, nil
}

// safeTraceID accepts what the API and the toolbox proxy send, an
// OpenTelemetry trace ID in hex, so an upstream that echoes a credential in
// the header cannot put it in the service log.
func safeTraceID(id string) bool {
	if len(id) < 16 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f' || 'A' <= r && r <= 'F' || r == '-') {
			return false
		}
	}
	return true
}

// holdsCredential reports whether id contains, or is part of, a credential
// this request or its call sent, so an echo that happens to fit the trace-ID
// shape is not logged either.
func holdsCredential(req *http.Request, id string) bool {
	if creds.RedactTokens(req.Context(), id) != id {
		return true
	}
	scheme, bearer, _ := strings.Cut(req.Header.Get("Authorization"), " ")
	return strings.EqualFold(scheme, "Bearer") && bearer != "" && (strings.Contains(bearer, id) || strings.Contains(id, bearer))
}

func withTraces(ctx context.Context) (context.Context, *callTraces) {
	traces := &callTraces{}
	return context.WithValue(ctx, traceKey{}, traces), traces
}
