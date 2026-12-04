// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type (
	callLabels  struct{ tool, outcome, client string }
	checkLabels struct{ kind, outcome string }
	cacheLabels struct{ name, result string }
)

var latencyBuckets = [...]float64{0.01, 0.1, 0.5, 1, 5, 15, 45, 120, 615}

type callMetric struct {
	count   uint64
	seconds float64
	buckets [len(latencyBuckets)]uint64
}

// Metrics has only bounded, server-selected labels; no identity is a label.
type Metrics struct {
	mu     sync.Mutex
	calls  map[callLabels]callMetric
	checks map[checkLabels]uint64
	caches map[cacheLabels]uint64
}

func newMetrics() *Metrics {
	return &Metrics{
		calls: make(map[callLabels]callMetric), checks: make(map[checkLabels]uint64),
		caches: make(map[cacheLabels]uint64),
	}
}

func (m *Metrics) call(labels callLabels, elapsed time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value := m.calls[labels]
	value.count++
	value.seconds += elapsed.Seconds()
	for i, upper := range latencyBuckets {
		if elapsed.Seconds() <= upper {
			value.buckets[i]++
		}
	}
	m.calls[labels] = value
}

func (m *Metrics) check(kind, outcome string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checks[checkLabels{kind, outcome}]++
}

func (m *Metrics) cache(name string, hit bool) {
	switch name {
	case "api_key", "recently_valid", "jwks", "authkit_exchange", "project_token", "sandbox_token", "metadata":
	default:
		name = "other"
	}
	result := "miss"
	if hit {
		result = "hit"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.caches[cacheLabels{name, result}]++
}

func (m *Metrics) text() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out strings.Builder
	out.WriteString("# TYPE daytona_mcp_tool_calls_total counter\n# TYPE daytona_mcp_tool_duration_seconds histogram\n")
	for labels, value := range m.calls {
		label := fmt.Sprintf(`tool=%q,outcome=%q,client=%q`, labels.tool, labels.outcome, labels.client)
		fmt.Fprintf(&out, "daytona_mcp_tool_calls_total{%s} %d\n", label, value.count)
		for i, upper := range latencyBuckets {
			fmt.Fprintf(&out, "daytona_mcp_tool_duration_seconds_bucket{%s,le=%q} %d\n",
				label, fmt.Sprint(upper), value.buckets[i])
		}
		fmt.Fprintf(&out, "daytona_mcp_tool_duration_seconds_bucket{%s,le=\"+Inf\"} %d\n", label, value.count)
		fmt.Fprintf(&out, "daytona_mcp_tool_duration_seconds_count{%s} %d\n", label, value.count)
		fmt.Fprintf(&out, "daytona_mcp_tool_duration_seconds_sum{%s} %g\n", label, value.seconds)
	}
	out.WriteString("# TYPE daytona_mcp_credential_checks_total counter\n")
	for labels, count := range m.checks {
		fmt.Fprintf(&out, "daytona_mcp_credential_checks_total{kind=%q,outcome=%q} %d\n", labels.kind, labels.outcome, count)
	}
	out.WriteString("# TYPE daytona_mcp_cache_requests_total counter\n")
	for labels, count := range m.caches {
		fmt.Fprintf(&out, "daytona_mcp_cache_requests_total{cache=%q,result=%q} %d\n", labels.name, labels.result, count)
	}
	return out.String()
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if _, err := io.WriteString(w, m.text()); err != nil {
		return // A disconnected scrape has no response to recover.
	}
}
