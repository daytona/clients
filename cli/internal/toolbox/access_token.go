// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"net/http"
	"strings"
	"time"

	genapi "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
)

// Sandbox operations a sandbox access token can grant (the toolbox areas the
// CLI uses, and the SSH gateway).
const (
	// OperationToolbox grants every toolbox route.
	OperationToolbox = "toolbox"
	// OperationExec grants processes and sessions.
	OperationExec = "toolbox:exec"
	// OperationFS grants the file routes.
	OperationFS = "toolbox:fs"
	// OperationSSH grants the SSH gateway.
	OperationSSH = "ssh"
)

// AccessTokenTTL is the lifetime the CLI asks for when it mints a sandbox
// access token for its own requests.
const AccessTokenTTL = 5 * time.Minute

// AccessTokenRequest is one `POST /sandboxes/{id}/access-token` body.
type AccessTokenRequest struct {
	// Operations the token grants; nil leaves it to the server (the minter's
	// full grantable set), an empty slice grants none.
	Operations []string
	// Ports are the private preview ports the token reaches; nil leaves it to
	// the server (all ports), an empty slice grants none.
	Ports []int32
	// TTL is the token's lifetime, rounded up to whole seconds; zero leaves
	// it to the server.
	TTL time.Duration
}

// AccessToken is a minted sandbox access token. ExpiresAt is zero when the
// response did not carry one; SandboxCredential refuses such a token because
// it renews by expires_at, while a single-use caller (sandbox ssh) can use it.
type AccessToken struct {
	Token     string
	ExpiresAt time.Time
}

// MintAccessToken mints a sandbox access token through the API
// (POST /sandboxes/{id}/access-token) with apiClient's credential.
func MintAccessToken(ctx context.Context, apiClient *api.Client, sandboxID string, request AccessTokenRequest) (AccessToken, error) {
	if id := strings.TrimSpace(sandboxID); id == "" || id == "." || id == ".." {
		return AccessToken{}, cerr.New(cerr.ExitFailure, "invalid sandbox id %q", sandboxID)
	}
	body := genapi.MintSandboxAccessTokenRequest{}
	if request.Operations != nil {
		operations := append([]string{}, request.Operations...)
		body.Operations = &operations
	}
	if request.Ports != nil {
		ports := append([]int32{}, request.Ports...)
		body.Ports = &ports
	}
	if request.TTL > 0 {
		seconds := int64((request.TTL + time.Second - 1) / time.Second)
		body.TtlSeconds = &seconds
	}
	var token genapi.SandboxAccessToken
	if err := apiClient.Do(ctx, http.MethodPost, "/sandboxes/"+strictPathSegment(sandboxID)+"/access-token", nil, body, &token); err != nil {
		return AccessToken{}, err
	}
	if token.AccessToken == "" {
		return AccessToken{}, cerr.New(cerr.ExitFailure, "sandbox access token response has an empty access_token")
	}
	if problem := api.CredentialProblem(token.AccessToken); problem != "" {
		return AccessToken{}, cerr.New(cerr.ExitFailure, "sandbox access token response has an access_token with %s", problem)
	}
	return AccessToken{Token: token.AccessToken, ExpiresAt: token.ExpiresAt}, nil
}

// accessTokenRefreshMargin is how long before its expires_at a sandbox access
// token is replaced, so a request never leaves with a token about to expire.
const accessTokenRefreshMargin = time.Minute

// SandboxCredential is the bearer of a toolbox client: a sandbox access token
// limited to the operations a command needs, minted on first use and minted
// again before the expires_at of the current one. A refused mint is an error;
// there is no fallback to the API credential.
type SandboxCredential struct {
	minter    *api.Client
	sandboxID string
	request   AccessTokenRequest
	now       func() time.Time

	// lock is a one-slot semaphore guarding the fields below and the mint:
	// concurrent requests of one command share a single mint, and a request
	// waiting for it gives up when its own context ends.
	lock      chan struct{}
	token     string
	refreshAt time.Time
}

// NewSandboxCredential returns a credential that mints tokens for sandboxID
// granting operations and no preview ports, with apiClient's credential.
func NewSandboxCredential(apiClient *api.Client, sandboxID string, operations []string) *SandboxCredential {
	// Every mint may exchange a rejected API credential once (a login's
	// short-lived token expires during a long command): the minter is a copy,
	// so re-arming it never changes apiClient.
	minter := apiClient.WithCredential(apiClient.Credential)
	return &SandboxCredential{
		minter:    minter,
		sandboxID: sandboxID,
		request:   AccessTokenRequest{Operations: append([]string{}, operations...), Ports: []int32{}, TTL: AccessTokenTTL},
		now:       time.Now,
		lock:      make(chan struct{}, 1),
	}
}

// Bearer returns the current token, minting one when there is none or the
// current one reaches its refresh time.
func (s *SandboxCredential) Bearer(ctx context.Context) (string, error) {
	select {
	case s.lock <- struct{}{}:
	case <-ctx.Done():
		return "", cerr.FromContext(ctx)
	}
	defer func() { <-s.lock }()
	if s.token != "" && s.now().Before(s.refreshAt) {
		return s.token, nil
	}
	return s.mintLocked(ctx)
}

// Rejected drops token after the toolbox refused it, so the next Bearer mints
// a fresh one; a token already replaced is left alone.
func (s *SandboxCredential) Rejected(token string) {
	s.lock <- struct{}{}
	defer func() { <-s.lock }()
	if s.token == token {
		s.token = ""
	}
}

func (s *SandboxCredential) mintLocked(ctx context.Context) (string, error) {
	s.minter.RearmUnauthorized()
	minted, err := MintAccessToken(ctx, s.minter, s.sandboxID, s.request)
	if err != nil {
		return "", err
	}
	// A held token is renewed by expires_at, so one without it cannot be held.
	if minted.ExpiresAt.IsZero() {
		return "", cerr.New(cerr.ExitFailure, "sandbox access token response has no expires_at")
	}
	// expires_at is read against the local clock, which may run ahead or
	// behind the API's. The API grants exactly the lifetime requested (it
	// refuses one over its cap rather than shortening it), so the token is
	// held for at most that lifetime counted from now: a clock running behind
	// cannot keep it past its real expiry, and one running ahead (expires_at
	// already past) does not mint again on every request.
	now := s.now()
	expiresAt := minted.ExpiresAt
	if s.request.TTL > 0 {
		if local := now.Add(s.request.TTL); !expiresAt.After(now) || expiresAt.After(local) {
			expiresAt = local
		}
	}
	margin := accessTokenRefreshMargin
	if lifetime := expiresAt.Sub(now); lifetime < 2*margin {
		margin = max(lifetime/2, 0)
	}
	s.token = minted.Token
	s.refreshAt = expiresAt.Add(-margin)
	return s.token, nil
}
