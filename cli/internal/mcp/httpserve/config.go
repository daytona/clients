// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OAuthConfig is the hosted operator configuration, not a local CLI sign-in.
type OAuthConfig struct {
	Issuer, ClientID, ClientSecret, APIResource string
	// AdvertiseScope lists SandboxAccessScope in the protected resource
	// metadata. Turn it on only once the authorization server grants that
	// scope: clients request the scopes listed there.
	AdvertiseScope bool
}

// Config describes one server process. No local user credential belongs here.
type Config struct {
	Policy           PolicyConfig
	APIURL           string
	Version          string
	OAuth            OAuthConfig
	RelaySecret      string
	AllowPrivateDial []netip.Prefix
	Logger           *slog.Logger
	Now              func() time.Time
	// Transport optionally supplies an operator-owned HTTP pool and TLS roots.
	// Authentication and metadata clients never follow redirects.
	Transport http.RoundTripper
	// Sandbox, when set, serves the Sandbox MCP instead (sandbox.go).
	Sandbox *SandboxConfig
	// Analytics, with a Token, sends tool-call analytics to PostHog
	// (analytics.go). Hosted Daytona MCP only.
	Analytics AnalyticsConfig
	// OpenAIAppsChallenge, when set, is served exactly, as plain text, at
	// /.well-known/openai-apps-challenge: the token OpenAI issues to verify
	// the server's domain before listing it as a plugin. Hosted Daytona MCP
	// only.
	OpenAIAppsChallenge string
}

var ErrConfiguration = errors.New("invalid MCP server configuration")

// maxAppsChallenge bounds OpenAIAppsChallenge, a short opaque token.
const maxAppsChallenge = 512

// validAppsChallenge reports whether token can be served exactly as one line
// of plain text: printable ASCII without spaces. Empty means unset.
func validAppsChallenge(token string) bool {
	if len(token) > maxAppsChallenge {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= ' ' || token[i] > '~' {
			return false
		}
	}
	return true
}

func resourceURL(policy PolicyConfig) (string, error) {
	raw := policy.PublicURL
	if raw == "" {
		host, port, err := net.SplitHostPort(policy.Listen)
		if err != nil {
			return "", ErrConfiguration
		}
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return "", fmt.Errorf("%w: --listen requires a fixed port unless --public-url is set", ErrConfiguration)
		}
		if host == "" {
			host = "127.0.0.1"
		}
		raw = "http://" + net.JoinHostPort(host, port) + "/mcp"
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" ||
		u.RawPath != "" || u.Path != "/mcp" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", ErrConfiguration
	}
	return strings.TrimRight(u.String(), "/"), nil
}
