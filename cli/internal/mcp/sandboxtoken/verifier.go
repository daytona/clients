// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package sandboxtoken verifies the platform's sandbox access tokens: ES256
// JWTs with the toolbox audience, signed by keys from the platform's JWKS.
// The Sandbox MCP verifies them before it reads a request body, so that only
// verified claims decide which tools a connection lists and which
// organization's share its requests count against. The toolbox proxy checks
// every forwarded request again; this is not the authorization boundary.
package sandboxtoken

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Audience is the toolbox audience of a sandbox access token.
const Audience = "daytona:toolbox"

const (
	maxTokenBytes = 16 << 10
	clockLeeway   = 60 * time.Second
)

var (
	// ErrInvalid is a token this server will not accept: answer 401.
	ErrInvalid = errors.New("invalid sandbox access token")
	// ErrUnavailable means the token could not be checked: answer 503.
	ErrUnavailable = errors.New("sandbox token keys are unavailable")
)

// Claims are a verified token's claims.
type Claims struct {
	Subject   string
	OrgID     string
	ProjectID string
	Region    string
	Scope     []string
	Expires   time.Time
}

// Allows reports whether the token's scope carries op or the bare toolbox
// wildcard, as the proxy decides it for a toolbox area.
func (c Claims) Allows(op string) bool {
	for _, granted := range c.Scope {
		if granted == op || granted == "toolbox" {
			return true
		}
	}
	return false
}

// Config configures a Verifier.
type Config struct {
	Issuer  string
	JWKSURL string
	// Client fetches the key set; nil uses a client with a 5-second timeout
	// that never follows redirects.
	Client *http.Client
	Now    func() time.Time
}

// Verifier checks sandbox access tokens against one issuer's key set.
type Verifier struct {
	issuer string
	now    func() time.Time
	keys   *keySet
}

// New validates the configuration. The key set is fetched on first use.
func New(config Config) (*Verifier, error) {
	if strings.TrimSpace(config.Issuer) == "" || config.Issuer != strings.TrimSpace(config.Issuer) {
		return nil, errors.New("sandbox token issuer must be set, without spaces")
	}
	// Normalized as the platform does: trailing slashes trimmed on both
	// sides, the rest matched exactly.
	config.Issuer = strings.TrimRight(config.Issuer, "/")
	if config.Issuer == "" {
		return nil, errors.New("sandbox token issuer must be set, without spaces")
	}
	u, err := url.Parse(config.JWKSURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("sandbox token JWKS URL must be an http(s) URL without user information")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Client == nil {
		config.Client = &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &Verifier{issuer: config.Issuer, now: config.Now, keys: newKeySet(config.JWKSURL, config.Client, config.Now)}, nil
}

// Ready reports whether a key set was ever fetched.
func (v *Verifier) Ready() bool { return v.keys.ready() }

// Warmup fetches the key set; it is safe to retry after a failure.
func (v *Verifier) Warmup(ctx context.Context) error { return v.keys.warmup(ctx) }

// Shaped reports whether token looks like a JWT, without checking it. Callers
// use it to refuse API keys and other credentials before verification.
func Shaped(token string) bool {
	return len(token) <= maxTokenBytes && strings.Count(token, ".") == 2
}

type header struct {
	Algorithm string          `json:"alg"`
	Type      string          `json:"typ"`
	KeyID     string          `json:"kid"`
	Critical  json.RawMessage `json:"crit"`
}

var strictBase64 = base64.RawURLEncoding.Strict()

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Verify returns the token's claims, ErrInvalid or ErrUnavailable.
func (v *Verifier) Verify(ctx context.Context, token string) (Claims, error) {
	if !Shaped(token) {
		return Claims{}, ErrInvalid
	}
	parts := strings.Split(token, ".")
	// Strict decoding: one spelling per token, so a token cannot be varied
	// to multiply the per-credential call limit.
	headerBytes, err := strictBase64.DecodeString(parts[0])
	if err != nil {
		return Claims{}, ErrInvalid
	}
	var h header
	// The algorithm is pinned before any key lookup, so a token naming
	// another algorithm, or none, never triggers a key-set refresh.
	if json.Unmarshal(headerBytes, &h) != nil || h.Algorithm != "ES256" || !strings.EqualFold(h.Type, "at+jwt") ||
		h.KeyID == "" || len(h.KeyID) > 256 || len(h.Critical) != 0 {
		return Claims{}, ErrInvalid
	}
	body, err := strictBase64.DecodeString(parts[1])
	if err != nil {
		return Claims{}, ErrInvalid
	}
	claims, err := v.claims(body)
	if err != nil {
		return Claims{}, err
	}
	signature, err := strictBase64.DecodeString(parts[2])
	if err != nil || len(signature) != 64 {
		return Claims{}, ErrInvalid
	}
	key, err := v.keys.key(ctx, h.KeyID)
	if err != nil {
		return Claims{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])
	if !ecdsa.Verify(key, digest[:], r, s) {
		return Claims{}, ErrInvalid
	}
	return claims, nil
}

type payload struct {
	Issuer    string  `json:"iss"`
	Audience  string  `json:"aud"`
	Subject   string  `json:"sub"`
	OrgID     string  `json:"org_id"`
	ProjectID string  `json:"project_id"`
	Region    *string `json:"region"`
	Scope     *string `json:"scope"`
	Expires   int64   `json:"exp"`
	Issued    int64   `json:"iat"`
	NotBefore *int64  `json:"nbf"`
	ID        string  `json:"jti"`
}

func (v *Verifier) claims(body []byte) (Claims, error) {
	// encoding/json matches keys case-insensitively and keeps the last
	// duplicate, so {"aud":…,"AUD":…} would choose silently. Refuse any key
	// that appears twice, in any case, before decoding.
	if duplicateKeys(body) {
		return Claims{}, ErrInvalid
	}
	var p payload
	decoder := json.NewDecoder(bytes.NewReader(body))
	if decoder.Decode(&p) != nil {
		return Claims{}, ErrInvalid
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Claims{}, ErrInvalid // trailing data after the claims object
	}
	now := v.now()
	expires := time.Unix(p.Expires, 0)
	issued := time.Unix(p.Issued, 0)
	switch {
	case strings.TrimRight(p.Issuer, "/") != v.issuer, p.Audience != Audience,
		p.Region == nil, p.Scope == nil || strings.TrimSpace(*p.Scope) == "",
		!uuidPattern.MatchString(p.Subject), !uuidPattern.MatchString(p.OrgID),
		!uuidPattern.MatchString(p.ProjectID), !uuidPattern.MatchString(p.ID),
		p.Expires <= 0 || now.After(expires.Add(clockLeeway)),
		p.Issued <= 0 || issued.After(now.Add(clockLeeway)) || !issued.Before(expires),
		p.NotBefore != nil && time.Unix(*p.NotBefore, 0).After(now.Add(clockLeeway)):
		return Claims{}, ErrInvalid
	}
	return Claims{
		Subject: strings.ToLower(p.Subject), OrgID: strings.ToLower(p.OrgID), ProjectID: strings.ToLower(p.ProjectID),
		Region: *p.Region, Scope: strings.Fields(*p.Scope), Expires: expires,
	}, nil
}

// duplicateKeys reports whether body is a JSON object with a key repeated
// under Unicode case folding, as encoding/json matches keys, or with more
// keys than a token carries. Invalid JSON reports false and fails decoding
// after.
func duplicateKeys(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	var seen []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		key, _ := token.(string)
		if len(seen) >= 64 {
			return true
		}
		for _, other := range seen {
			if strings.EqualFold(key, other) {
				return true
			}
		}
		seen = append(seen, key)
		var skip json.RawMessage
		if decoder.Decode(&skip) != nil {
			return false
		}
	}
	return false
}
