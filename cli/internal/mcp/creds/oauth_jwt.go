// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
)

type oauthAudience []string

func (a *oauthAudience) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil && one != "" {
		*a = []string{one}
		return nil
	}
	var many []string
	if json.Unmarshal(data, &many) != nil || len(many) == 0 || slices.Contains(many, "") {
		return invalidBearer()
	}
	*a = many
	return nil
}

type oauthActor struct {
	Subject string          `json:"sub"`
	Prior   json.RawMessage `json:"act"`
}

type oauthClaims struct {
	Issuer     string        `json:"iss"`
	Audience   oauthAudience `json:"aud"`
	Subject    string        `json:"sub"`
	ClientID   string        `json:"client_id"`
	OrgID      *string       `json:"org_id"`
	Expires    int64         `json:"exp"`
	Issued     int64         `json:"iat"`
	NotBefore  *int64        `json:"nbf"`
	SubProfile *string       `json:"sub_profile"`
	Actor      *oauthActor   `json:"act"`
	// Scope is kept raw: a value of another type grants nothing, and must
	// not make the token unreadable.
	Scope json.RawMessage `json:"scope"`
}

// grants reports whether the space-delimited scope claim lists scope.
func (c oauthClaims) grants(scope string) bool {
	var granted string
	if json.Unmarshal(c.Scope, &granted) != nil {
		return false
	}
	return slices.Contains(strings.Split(granted, " "), scope)
}

type oauthHeader struct {
	Algorithm string          `json:"alg"`
	KeyID     string          `json:"kid"`
	Critical  json.RawMessage `json:"crit"`
	Encoded   json.RawMessage `json:"b64"`
}

func (o *oauthAuthority) verify(ctx context.Context, token, audience string) (oauthClaims, error) {
	var claims oauthClaims
	if len(token) > 32<<10 {
		return claims, invalidBearer()
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return claims, invalidBearer()
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return claims, invalidBearer()
	}
	var header oauthHeader
	if json.Unmarshal(headerBytes, &header) != nil || header.Algorithm != "RS256" ||
		header.KeyID == "" || len(header.KeyID) > 256 || len(header.Critical) != 0 ||
		len(header.Encoded) != 0 && !bytes.Equal(bytes.TrimSpace(header.Encoded), []byte("true")) {
		return claims, invalidBearer()
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(body, &claims) != nil {
		return oauthClaims{}, invalidBearer()
	}
	now := o.auth.options.Now().Unix()
	if claims.Issuer != o.auth.options.OAuthIssuer || !slices.Contains(claims.Audience, audience) ||
		claims.Subject == "" || claims.ClientID == "" || claims.Expires <= now || claims.Issued <= 0 || claims.Issued > now+60 ||
		claims.OrgID != nil && *claims.OrgID == "" ||
		claims.Issued >= claims.Expires || claims.NotBefore != nil && (*claims.NotBefore > now+60 || *claims.NotBefore >= claims.Expires) ||
		claims.SubProfile != nil && *claims.SubProfile == "ai_agent" {
		return oauthClaims{}, invalidBearer()
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return oauthClaims{}, invalidBearer()
	}
	key, err := o.jwks.key(ctx, header.KeyID)
	if err != nil {
		return oauthClaims{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil {
		return oauthClaims{}, invalidBearer()
	}
	return claims, nil
}
