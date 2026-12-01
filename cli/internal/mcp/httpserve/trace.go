// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"net/http"
	"slices"
	"sync"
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
	if !safeTraceID(id) {
		return response, nil
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if len(collector.ids) < 64 && !slices.Contains(collector.ids, id) {
		collector.ids = append(collector.ids, id)
	}
	return response, nil
}

func safeTraceID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' || r == '-') {
			return false
		}
	}
	return true
}

func withTraces(ctx context.Context) (context.Context, *callTraces) {
	traces := &callTraces{}
	if previous, ok := ctx.Value(traceKey{}).(*callTraces); ok {
		traces.ids = previous.snapshot()
	}
	return context.WithValue(ctx, traceKey{}, traces), traces
}
