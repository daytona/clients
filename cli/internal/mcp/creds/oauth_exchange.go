// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	exchangeGrant = "urn:ietf:params:oauth:grant-type:token-exchange"
	accessType    = "urn:ietf:params:oauth:token-type:access_token"
)

type oauthIdentity struct{ subject, client, organization string }

func (c oauthClaims) identity() oauthIdentity {
	organization := ""
	if c.OrgID != nil {
		organization = *c.OrgID
	}
	return oauthIdentity{subject: c.Subject, client: c.ClientID, organization: organization}
}

type oauthExchange struct {
	token string
	until time.Time
}

type oauthAuthority struct {
	auth      *Authenticator
	jwks      *oauthJWKS
	exchanges *Cache[[32]byte, *oauthExchange]
	projects  *Cache[oauthProjectKey, *oauthProjectToken]
	defaults  *Cache[oauthIdentity, string]
	exFlights authFlights[*oauthExchange]
	prFlights authFlights[*oauthProjectToken]
}

func newOAuthAuthority(a *Authenticator) *oauthAuthority {
	return &oauthAuthority{auth: a, jwks: &oauthJWKS{auth: a},
		exchanges: authCache[[32]byte, *oauthExchange](a, 10000),
		projects:  authCache[oauthProjectKey, *oauthProjectToken](a, 10000),
		defaults:  authCache[oauthIdentity, string](a, 10000)}
}

func (o *oauthAuthority) exchange(ctx context.Context, credential *OAuth) (*oauthExchange, error) {
	if !o.auth.options.Now().Before(time.Unix(credential.claims.Expires, 0)) {
		return nil, invalidBearer()
	}
	hash := sha256.Sum256([]byte(credential.bearer))
	cached, hit := o.exchanges.Get(hash)
	o.auth.observe("authkit_exchange", hit)
	if hit {
		return cached, nil
	}
	return o.exFlights.do(ctx, hex.EncodeToString(hash[:]), func(ctx context.Context) (*oauthExchange, error) {
		if cached, ok := o.exchanges.Get(hash); ok {
			return cached, nil
		}
		// Start the deadline before the request: network delay cannot extend
		// revocation propagation past five minutes.
		started := o.auth.options.Now()
		form := url.Values{
			"client_id": {o.auth.options.OAuthClientID}, "client_secret": {o.auth.options.OAuthClientSecret},
			"grant_type": {exchangeGrant}, "subject_token": {credential.bearer},
			"subject_token_type": {accessType}, "resource": {o.auth.options.APIResource},
		}
		endpoint := strings.TrimRight(o.auth.options.OAuthIssuer, "/") + "/oauth2/token"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return nil, authUnavailable()
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response, err := oauthHTTP(o.auth.options.OAuthTransport).Do(req)
		if err != nil {
			return nil, authUnavailable()
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusTooManyRequests {
			return nil, authLimited(response.Header.Get("Retry-After"))
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
		if err != nil || len(body) > 64<<10 {
			return nil, authUnavailable()
		}
		var wire struct {
			Token     string `json:"access_token"`
			TokenType string `json:"token_type"`
			Error     string `json:"error"`
		}
		if json.Unmarshal(body, &wire) != nil {
			return nil, authUnavailable()
		}
		switch {
		case response.StatusCode == http.StatusBadRequest && wire.Error == "invalid_grant":
			return nil, invalidBearer()
		case response.StatusCode != http.StatusOK:
			return nil, authUnavailable()
		}
		claims, err := o.verify(ctx, wire.Token, o.auth.options.APIResource)
		if err != nil || !strings.EqualFold(wire.TokenType, "Bearer") ||
			claims.identity() != credential.claims.identity() || claims.Expires > credential.claims.Expires ||
			claims.Actor == nil || claims.Actor.Subject != o.auth.options.OAuthClientID || len(claims.Actor.Prior) != 0 {
			return nil, authUnavailable()
		}
		until := earlier(started.Add(5*time.Minute), time.Unix(claims.Expires, 0).Add(-time.Minute))
		if !o.auth.options.Now().Before(until) {
			// A short remaining source lifetime is not an infrastructure fault:
			// the client must refresh at its authorization server.
			return nil, invalidBearer()
		}
		result := &oauthExchange{token: wire.Token, until: until}
		o.exchanges.Set(hash, result, until)
		return result, nil
	})
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (o *oauthAuthority) invalidateExchange(credential *OAuth, rejected *oauthExchange) {
	hash := sha256.Sum256([]byte(credential.bearer))
	o.exchanges.DeleteIf(hash, func(current *oauthExchange) bool { return current == rejected })
}
