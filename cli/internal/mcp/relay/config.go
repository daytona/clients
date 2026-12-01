// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package relay signs API requests with caller-address attestations.
package relay

import (
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrSecret        = errors.New("relay: secret must encode exactly 32 bytes of hex")
	ErrDestination   = errors.New("relay: destination is not an approved API base")
	ErrTarget        = errors.New("relay: request target is not in canonical wire form")
	ErrAuthorization = errors.New("relay: exactly one unpadded ASCII bearer is required")
	ErrCaller        = errors.New("relay: API-key caller address is missing or invalid")
	ErrTimestamp     = errors.New("relay: timestamp precedes the Unix epoch")
	ErrMethod        = errors.New("relay: invalid request method")
	ErrRedirect      = errors.New("relay: redirects are forbidden")
)

// Config approves only API URLs from operator configuration or the region catalog.
// Never include an AuthKit URL, toolbox URL, or a URL supplied by a tool argument.
type Config struct {
	SecretHex   string
	APIBaseURLs []string
	Now         func() time.Time
}

type apiBase struct {
	scheme string
	host   string
	path   string
}

// NewTransport builds an immutable signer over next (nil uses DefaultTransport).
// Prefer NewClient, which also installs the client's redirect policy.
func NewTransport(next http.RoundTripper, config Config) (*Transport, error) {
	if len(config.SecretHex) != 64 {
		return nil, ErrSecret
	}
	var secret [32]byte
	if _, err := hex.Decode(secret[:], []byte(config.SecretHex)); err != nil {
		return nil, ErrSecret
	}
	if len(config.APIBaseURLs) == 0 {
		return nil, ErrDestination
	}
	bases := make([]apiBase, 0, len(config.APIBaseURLs))
	for _, raw := range config.APIBaseURLs {
		u, err := url.Parse(raw)
		if err != nil || !validURL(u) || u.RawQuery != "" || u.ForceQuery {
			return nil, ErrDestination
		}
		if _, err := requestTarget(u); err != nil {
			return nil, ErrDestination
		}
		bases = append(bases, apiBase{u.Scheme, strings.ToLower(u.Host), strings.TrimRight(u.EscapedPath(), "/")})
	}
	if next == nil {
		next = http.DefaultTransport
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	return &Transport{secret: secret, bases: bases, next: next, now: now}, nil
}

// NewClient clones base and installs signing plus a no-redirect policy.
// A nil base gets a 60-second timeout. Regional API clients must approve their
// catalog base at construction, reusing the same underlying pooled transport.
func NewClient(base *http.Client, config Config) (*http.Client, error) {
	client := http.Client{Timeout: 60 * time.Second}
	if base != nil {
		client = *base
	}
	transport, err := NewTransport(client.Transport, config)
	if err != nil {
		return nil, err
	}
	client.Transport = transport
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client, nil
}

func validURL(u *url.URL) bool {
	if u == nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawFragment != "" || u.OmitHost {
		return false
	}
	for _, b := range []byte(u.Host) {
		if b <= ' ' || b >= 0x7f || strings.ContainsRune("\\%/?#", rune(b)) {
			return false
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	return !strings.HasSuffix(u.Host, ":")
}

func (t *Transport) approves(r *http.Request) bool {
	if !validURL(r.URL) || (r.Host != "" && !strings.EqualFold(r.Host, r.URL.Host)) {
		return false
	}
	for _, base := range t.bases {
		if base.scheme == r.URL.Scheme && strings.EqualFold(base.host, r.URL.Host) {
			path := r.URL.EscapedPath()
			if base.path == "" || path == base.path || strings.HasPrefix(path, base.path+"/") {
				return true
			}
		}
	}
	return false
}
