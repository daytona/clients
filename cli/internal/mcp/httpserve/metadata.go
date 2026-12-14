// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var errMetadata = errors.New("authorization metadata is unavailable")

// SandboxAccessScope is the OAuth scope that grants an MCP client access to
// the user's Daytona sandboxes. The platform refuses hosted OAuth tokens
// without it once the deployment requires it.
const SandboxAccessScope = "sandboxes-access"

// advertisedScopes are the scopes a client requests for the hosted MCP.
// offline_access keeps a refresh token: clients request exactly the listed
// scopes, and the authorization server grants a standard scope only when it
// is requested.
var advertisedScopes = []string{SandboxAccessScope, "offline_access"}

const resourceDocumentation = "https://www.daytona.com/docs/mcp"

type protectedResource struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported,omitempty"`
	BearerMethods        []string `json:"bearer_methods_supported"`
	Name                 string   `json:"resource_name"`
	Documentation        string   `json:"resource_documentation"`
}

type metadataCache struct {
	mu         sync.Mutex
	issuer     string
	client     *http.Client
	now        func() time.Time
	body       []byte
	expires    time.Time
	retry      time.Time
	refreshing chan struct{}
	observe    func(string, bool)
	logger     *slog.Logger
}

func (m *metadataCache) get(ctx context.Context) ([]byte, error) {
	for {
		m.mu.Lock()
		if m.now().Before(m.expires) || m.now().Before(m.retry) {
			body := m.body
			m.mu.Unlock()
			m.observe("metadata", len(body) > 0)
			if len(body) == 0 {
				return nil, errMetadata
			}
			return body, nil
		}
		if pending := m.refreshing; pending != nil {
			body := m.body
			m.mu.Unlock()
			if len(body) > 0 {
				m.observe("metadata", true)
				return body, nil
			}
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		m.refreshing = make(chan struct{})
		m.mu.Unlock()
		m.observe("metadata", false)
		body, err := m.fetch(ctx)
		m.mu.Lock()
		if err == nil {
			m.body, m.expires = body, m.now().Add(time.Hour)
		} else if ctx.Err() == nil {
			m.retry = m.now().Add(30 * time.Second)
		}
		close(m.refreshing)
		m.refreshing = nil
		body = m.body
		m.mu.Unlock()
		if err != nil && ctx.Err() == nil && m.logger != nil {
			level := slog.LevelWarn
			if len(body) == 0 {
				level = slog.LevelError
			}
			m.logger.LogAttrs(ctx, level, "mcp authorization metadata refresh failed")
		}
		if len(body) > 0 {
			return body, nil
		}
		return nil, err
	}
}

func (m *metadataCache) fetch(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	discovery, err := url.Parse(m.issuer)
	if err != nil {
		return nil, errMetadata
	}
	const wellKnown = "/.well-known/oauth-authorization-server"
	discovery.RawPath = wellKnown + strings.TrimSuffix(discovery.EscapedPath(), "/")
	discovery.Path = wellKnown + strings.TrimSuffix(discovery.Path, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discovery.String(), nil)
	if err != nil {
		return nil, errMetadata
	}
	response, err := m.client.Do(req)
	if err != nil {
		return nil, errMetadata
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errMetadata
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(body) > limit {
		return nil, errMetadata
	}
	var document struct {
		Issuer string `json:"issuer"`
	}
	if err := json.Unmarshal(body, &document); err != nil || document.Issuer != m.issuer {
		return nil, errMetadata
	}
	return body, nil
}

func (m *metadataCache) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := m.get(req.Context())
	if err != nil {
		http.Error(w, errMetadata.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=60")
	if _, err := w.Write(body); err != nil {
		return
	}
}
