// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
)

type identityKey struct{}

// WithClientIdentity supplies request-local MCP client attribution.
func WithClientIdentity(ctx context.Context, client string) context.Context {
	client = sanitizeIdentity(client)
	ctx = context.WithValue(ctx, identityKey{}, client)
	return api.WithRequestIdentity(ctx, api.RequestIdentity{Source: "mcp", Version: app.Version,
		UserAgent: fmt.Sprintf("daytona-mcp/%s (%s)", app.Version, client)})
}

func sanitizeIdentity(s string) string {
	runes := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
	if len(runes) > 128 {
		runes = runes[:128]
	}
	if len(runes) == 0 {
		return "unknown"
	}
	return string(runes)
}

// ClientIdentity is safe for use in an HTTP header.
func ClientIdentity(ctx context.Context) string {
	if s, ok := ctx.Value(identityKey{}).(string); ok {
		return s
	}
	return "unknown"
}

// SetIdentity configures a fresh API client without installing a retry hook.
func SetIdentity(ctx context.Context, c *api.Client) {
	c.Source = "mcp"
	c.UserAgent = fmt.Sprintf("daytona-mcp/%s (%s)", c.Version, ClientIdentity(ctx))
	c.OnUnauthorized = nil
	c.RetryForbidden = false
	client := *c.HTTP
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	if _, bounded := transport.(boundedTransport); !bounded {
		transport = boundedTransport{next: transport}
	}
	client.Transport = transport
	client.Timeout = 0
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.HTTP = &client
}

// TokenExpiry reads expiry only for local refresh scheduling, never authorization.
// The issuer/API, not this unverified claim, is responsible for authentication.
func TokenExpiry(token string) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(parts[1]) > 16<<10 {
		return time.Time{}
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(data, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

// Unauthorized recognizes the existing transport's wrapped API error.
func Unauthorized(err error) bool {
	return statusOf(err) == http.StatusUnauthorized
}
