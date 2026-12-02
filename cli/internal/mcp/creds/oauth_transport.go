// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
)

type callerAddressKey struct{}

// CallerAddress is the address API transports attest. An invalid address means
// a verified/derived credential, which must carry an empty-address relay MAC.
func CallerAddress(ctx context.Context) netip.Addr {
	address, _ := ctx.Value(callerAddressKey{}).(netip.Addr)
	return address
}

type callerTransport struct {
	caller netip.Addr
	next   http.RoundTripper
}

func (t callerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := context.WithValue(req.Context(), callerAddressKey{}, t.caller)
	return t.next.RoundTrip(req.Clone(ctx))
}

type apiKeyTransport struct {
	provider *APIKey
	next     http.RoundTripper
}

func (t apiKeyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, err := t.provider.checked(req.Context()); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	return (callerTransport{caller: t.provider.caller, next: t.next}).RoundTrip(req)
}

func (a *Authenticator) apiClient(ctx context.Context, bearer, base string) *api.Client {
	ObserveToken(ctx, bearer)
	client := api.New(base, bearer, app.Version)
	client.HTTP.Transport = a.options.APITransport(base)
	SetIdentity(ctx, client)
	return client
}

func apiRetryAfter(err error) string {
	var upstream *api.APIError
	if errors.As(err, &upstream) {
		return upstream.RetryAfter
	}
	return ""
}

func oauthHTTP(transport http.RoundTripper) *http.Client {
	return &http.Client{Transport: transport, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// oauthRetryTransport retries read-only API requests once on a 401.
// Each request keeps its own bearer even while another request refreshes;
// write requests are never replayed.
type oauthRetryTransport struct {
	provider *OAuth
	next     http.RoundTripper
}

func (oauthRetryTransport) MCPRetriesUnauthorized() {}

func (t oauthRetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	current, err := t.provider.token(req.Context())
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	request := req.Clone(req.Context())
	ObserveToken(req.Context(), t.provider.bearer)
	ObserveToken(req.Context(), current.token)
	request.Header.Set("Authorization", "Bearer "+current.token)
	response, err := t.next.RoundTrip(request)
	if err != nil || response.StatusCode != http.StatusUnauthorized {
		return response, err
	}
	// A rejected token is dropped either way; only a read is sent again.
	rejected := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
	t.provider.InvalidateAPI(rejected)
	if !readOnlyRequest(req) || req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return response, nil
	}
	fresh, err := t.provider.token(req.Context())
	if err != nil {
		response.Body.Close()
		return nil, err
	}
	if fresh.token == rejected {
		return response, nil
	}
	retry := req.Clone(req.Context())
	if req.GetBody != nil {
		retry.Body, err = req.GetBody()
		if err != nil {
			response.Body.Close()
			return nil, err
		}
	}
	response.Body.Close()
	retry.Header.Set("Authorization", "Bearer "+fresh.token)
	ObserveToken(req.Context(), fresh.token)
	return t.next.RoundTrip(retry)
}
