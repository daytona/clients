// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// PreviewLink returns a preview URL and token, privately exposing port first
// if needed. Public endpoints return an empty token. Private endpoints prefer
// a newly minted token scoped to this port alone, minted in place of the
// preview route's token (the route is then not called); caller-supplied
// sandbox credentials and mint failures use the preview route's token.
// A mint failure is returned when the route has no URL or private token.
// Invalid or reserved preview ports return ErrBadRequest locally.
// Deleted or deleting sandboxes return ErrConflict.
func (p *Ports) PreviewLink(ctx context.Context, port int) (*PreviewLink, error) {
	if err := validatePreviewPort(port); err != nil {
		return nil, err
	}
	path, err := p.portPath(port)
	if err != nil {
		return nil, err
	}
	var raw JSONValue
	err = p.sandbox.client.api().do(ctx, apiRequest{Path: path, Result: &raw})
	var endpoint *PreviewEndpoint
	switch {
	case errorStatus(err) == http.StatusNotFound:
		endpoint, err = p.Expose(ctx, port, nil)
	case err == nil:
		endpoint, err = parsePreviewEndpoint(raw)
	}
	if err != nil {
		return nil, err
	}
	if endpoint.Public {
		return &PreviewLink{URL: endpoint.URL}, nil
	}
	// Only a token minted here has known port-scoped provenance; the preview
	// route declares no claim for recognizing such tokens. When the mint
	// succeeds and the endpoint read above gave the URL, the preview route
	// (which mints a token of its own) is not called.
	minted, mintErr := p.sandbox.auth.previewToken(ctx, port)
	if ctx.Err() != nil {
		return nil, transportError(ctx, ctx.Err())
	}
	if errors.Is(mintErr, ErrClientClosed) {
		return nil, mintErr
	}
	// The scoped token never enters the toolbox auth cache.
	if minted.token != "" && endpoint.URL != "" {
		return &PreviewLink{URL: endpoint.URL, Token: minted.token, ExpiresAt: minted.expiresAt}, nil
	}
	return p.routePreviewLink(ctx, path, endpoint.URL, minted, mintErr)
}

// routePreviewLink returns the preview route's link for path: its URL (else
// endpointURL) with the scoped token minted, when there is one, else the
// route's own token. A best-effort scoped mint that failed does not discard a
// usable route link; it is returned when the route has no URL or token.
func (p *Ports) routePreviewLink(
	ctx context.Context, path, endpointURL string, minted cachedToken, mintErr error,
) (*PreviewLink, error) {
	var raw JSONValue
	if err := p.sandbox.client.api().do(ctx, apiRequest{
		Method: http.MethodPost, Path: path + "/preview-url", Result: &raw,
	}); err != nil {
		return nil, err
	}
	object, err := parseObject(raw, "preview url")
	if err != nil {
		return nil, err
	}
	address, err := field[string](object, "url", true)
	if err != nil {
		return nil, err
	}
	token, err := field[string](object, "token", true)
	if err != nil {
		return nil, err
	}
	if address == "" {
		address = endpointURL
	}
	if minted.token != "" {
		return &PreviewLink{URL: address, Token: minted.token, ExpiresAt: minted.expiresAt}, nil
	}
	if mintErr != nil && (address == "" || token == "") {
		return nil, mintErr
	}
	return &PreviewLink{URL: address, Token: token, ExpiresAt: previewTokenExpiry(token)}, nil
}

// SignedPreviewLink returns a private, time-limited URL that carries its own
// token in the hostname, so it needs no request headers. It is not
// credential-free: anyone who holds the URL can open the port until it
// expires. For a URL that needs no credential, use Expose with Public: true.
// Nil options or zero ExpiresIn selects the 60-second server default.
// Positive lifetimes must be whole seconds; the deployment caps the maximum,
// typically seven days. Invalid ports, reserved daemon ports, and
// non-whole-second or negative lifetimes return
// ErrBadRequest locally. Unavailable sandboxes may return ErrConflict.
func (p *Ports) SignedPreviewLink(
	ctx context.Context, port int, opts *SignedPreviewLinkOptions,
) (*SignedPreviewLink, error) {
	if err := validatePreviewPort(port); err != nil {
		return nil, err
	}
	body := struct {
		ExpiresInSeconds int64 `json:"expires_in_seconds,omitempty"`
	}{}
	var expiresIn time.Duration
	if opts != nil {
		expiresIn = opts.ExpiresIn
	}
	if expiresIn < 0 || expiresIn%time.Second != 0 {
		return nil, badRequest("ExpiresIn must be a positive whole-second duration, or zero for the default")
	}
	body.ExpiresInSeconds = int64(expiresIn / time.Second)
	path, err := p.portPath(port)
	if err != nil {
		return nil, err
	}
	var raw JSONValue
	if requestErr := p.sandbox.client.api().do(ctx, apiRequest{
		Method: http.MethodPost, Path: path + "/signed-preview-urls", Body: body, Result: &raw,
	}); requestErr != nil {
		return nil, requestErr
	}
	object, err := parseObject(raw, "signed preview url")
	if err != nil {
		return nil, err
	}
	address, err := field[string](object, "url", true)
	if err != nil {
		return nil, err
	}
	token, err := field[string](object, "token", true)
	if err != nil {
		return nil, err
	}
	if _, fieldErr := field[string](object, "expires_at", true); fieldErr != nil {
		return nil, fieldErr
	}
	expiry, err := timestampField(object, "expires_at")
	if err != nil {
		return nil, err
	}
	return &SignedPreviewLink{URL: address, Token: token, ExpiresAt: expiry}, nil
}
