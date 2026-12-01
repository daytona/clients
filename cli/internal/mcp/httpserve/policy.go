// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// PolicyConfig configures the HTTP trust boundary independently of credentials.
type PolicyConfig struct {
	Listen, PublicURL string
	PublicURLExplicit bool
	AllowedOrigins    []string
	TrustedProxies    []netip.Prefix
}

// Policy is immutable after construction and safe for concurrent requests.
type Policy struct {
	public         bool
	listenHost     string
	publicHost     string
	allowedOrigins map[string]struct{}
	trustedProxies []netip.Prefix
}

// NewPolicy parses listener, public URL and network trust configuration.
func NewPolicy(cfg PolicyConfig) (*Policy, error) {
	listen := cfg.Listen
	if listen == "" {
		listen = "127.0.0.1:8080"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil || !policyPort(port) {
		return nil, &ConfigurationError{"listen", "must be a host and numeric port"}
	}
	authority := net.JoinHostPort(host, port)
	listenHost, ok := policyHost(authority)
	if host != "" && !ok {
		return nil, &ConfigurationError{"listen", "must have a valid host"}
	}
	p := &Policy{
		public:         cfg.PublicURLExplicit && !policyLoopback(listenHost),
		listenHost:     listenHost,
		allowedOrigins: make(map[string]struct{}, len(cfg.AllowedOrigins)),
		trustedProxies: slices.Clone(cfg.TrustedProxies),
	}
	if addr, err := netip.ParseAddr(listenHost); err == nil && addr.IsUnspecified() {
		p.listenHost = ""
	}
	if cfg.PublicURLExplicit || cfg.PublicURL != "" {
		u, err := url.Parse(cfg.PublicURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
			u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(cfg.PublicURL, "#") {
			return nil, &ConfigurationError{"public-url", "must be an HTTP(S) URL without credentials, query or fragment"}
		}
		if _, ok := policyHost(u.Host); !ok {
			return nil, &ConfigurationError{"public-url", "must have a valid host"}
		}
		if cfg.PublicURLExplicit {
			p.publicHost = strings.ToLower(u.Host)
		}
	}
	for _, origin := range cfg.AllowedOrigins {
		u, err := url.Parse(origin)
		if origin != "null" && (err != nil || u.Host == "" ||
			(u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
			u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(origin, "#")) {
			return nil, &ConfigurationError{"allowed-origin", "must be an HTTP(S) origin or null"}
		}
		if origin != "null" {
			if _, ok := policyHost(u.Host); !ok {
				return nil, &ConfigurationError{"allowed-origin", "must have a valid host"}
			}
		}
		p.allowedOrigins[origin] = struct{}{}
	}
	for i, prefix := range p.trustedProxies {
		if !prefix.IsValid() {
			return nil, &ConfigurationError{"trusted-proxy", "must be a valid IP prefix"}
		}
		if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		p.trustedProxies[i] = prefix.Masked()
	}
	return p, nil
}

func policyPort(port string) bool {
	if port == "" || strings.IndexFunc(port, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return false
	}
	_, err := strconv.ParseUint(port, 10, 16)
	return err == nil
}

// policyHost parses an HTTP authority without DNS lookup.
func policyHost(authority string) (string, bool) {
	if authority == "" || strings.ContainsAny(authority, "/\\?#@ \t\r\n") {
		return "", false
	}
	u, err := url.Parse("//" + authority)
	if err != nil || u.Hostname() == "" || u.Port() != "" && !policyPort(u.Port()) ||
		strings.HasSuffix(authority, ":") {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" || strings.Contains(host, ":") && !strings.HasPrefix(authority, "[") {
			return "", false
		}
		return addr.Unmap().String(), true
	}
	if strings.ContainsAny(authority, "[]") || strings.Contains(authority, ":") && u.Port() == "" {
		return "", false
	}
	for _, ch := range host {
		if ch != '.' && ch != '-' && (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') {
			return "", false
		}
	}
	normalized := strings.TrimSuffix(host, ".")
	return normalized, normalized != ""
}

func policyLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}
