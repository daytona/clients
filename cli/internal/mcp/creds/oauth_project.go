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

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/google/uuid"
)

type oauthProjectKey struct {
	identity oauthIdentity
	project  string
}

type oauthProjectToken struct {
	token   string
	project Project
	expires time.Time
	origin  *oauthExchange
}

func (o *oauthAuthority) projectToken(ctx context.Context, credential *OAuth) (*oauthProjectToken, error) {
	exchange, err := o.exchange(ctx, credential)
	if err != nil {
		return nil, err
	}
	key := oauthProjectKey{identity: credential.claims.identity(), project: credential.requested}
	if key.project == "" {
		key.project, _ = o.defaults.Get(key.identity)
	}
	cached, hit := o.projects.Get(key)
	hit = hit && cached.origin == exchange
	o.auth.observe("project_token", hit)
	if hit {
		return cached, nil
	}
	// A JSON tuple cannot collide when a client ID or subject contains separators.
	encoded, err := json.Marshal([]string{key.identity.subject, key.identity.client, key.identity.organization, key.project,
		fmt.Sprintf("%p", exchange)})
	if err != nil {
		return nil, authUnavailable()
	}
	return o.prFlights.do(ctx, string(encoded), func() (*oauthProjectToken, error) {
		if key.project == "" {
			key.project, _ = o.defaults.Get(key.identity)
		}
		if cached, ok := o.projects.Get(key); ok && cached.origin == exchange {
			return cached, nil
		}
		result, err := o.mintProject(ctx, credential, exchange)
		if Unauthorized(err) {
			o.invalidateExchange(credential, exchange)
			exchange, err = o.exchange(ctx, credential)
			if err == nil {
				result, err = o.mintProject(ctx, credential, exchange)
			}
		}
		if err != nil {
			return nil, err
		}
		if !o.auth.options.Now().Before(result.origin.until) {
			return nil, authUnavailable()
		}
		until := earlier(result.expires.Add(-time.Minute), result.origin.until)
		key.project = result.project.ID
		o.projects.Set(key, result, until)
		if credential.requested == "" {
			o.defaults.Set(key.identity, key.project, until)
		}
		return result, nil
	})
}

func (o *oauthAuthority) mintProject(ctx context.Context, credential *OAuth, exchange *oauthExchange) (*oauthProjectToken, error) {
	audience := "daytona:api"
	body := gen.ExchangeTokenRequest{GrantType: exchangeGrant, SubjectTokenType: accessType,
		SubjectToken: exchange.token, Audience: &audience}
	if credential.requested != "" {
		id, err := uuid.Parse(credential.requested)
		if err != nil {
			return nil, &api.APIError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "Project not found", Source: "API"}
		}
		body.ProjectId = &id
	}
	exchangeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := o.auth.apiClient(exchangeCtx, exchange.token, o.auth.options.APIBase)
	client.HTTP.Transport = callerTransport{next: client.HTTP.Transport}
	started := o.auth.options.Now()
	var wire gen.TokenExchange
	if err := client.Do(exchangeCtx, http.MethodPost, "/auth/token", nil, body, &wire); err != nil {
		return nil, err
	}
	// This token came directly from the API over its configured transport.
	// Its claims determine cache scheduling and the resolved project only.
	parts := strings.Split(wire.AccessToken, ".")
	if len(parts) != 3 || len(wire.AccessToken) > 32<<10 || api.CredentialProblem(wire.AccessToken) != "" || wire.ExpiresIn <= 0 ||
		wire.ExpiresIn > int64((1<<63-1)/time.Second) || !strings.EqualFold(wire.TokenType, "Bearer") || wire.IssuedTokenType != accessType {
		return nil, authUnavailable()
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		ProjectID string        `json:"project_id"`
		OrgID     string        `json:"org_id"`
		Audience  oauthAudience `json:"aud"`
		Expires   int64         `json:"exp"`
	}
	if err != nil || json.Unmarshal(raw, &claims) != nil || claims.ProjectID == "" || claims.OrgID == "" ||
		len(claims.Audience) != 1 || claims.Audience[0] != audience || claims.Expires <= o.auth.options.Now().Unix() ||
		credential.requested != "" && claims.ProjectID != credential.requested {
		return nil, authUnavailable()
	}
	expires := earlier(time.Unix(claims.Expires, 0), started.Add(time.Duration(wire.ExpiresIn)*time.Second))
	return &oauthProjectToken{token: wire.AccessToken, expires: expires, origin: exchange,
		project: Project{ID: claims.ProjectID, Name: claims.ProjectID, OrgID: claims.OrgID}}, nil
}
