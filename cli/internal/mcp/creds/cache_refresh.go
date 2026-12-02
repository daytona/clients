// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"net/http"
	"strings"

	"github.com/daytona/clients/cli/internal/api"
)

// profileTransport owns the one authentication retry. Cached derived keys may
// refresh on a permission refusal, which precedes dispatch, including writes.
type profileTransport struct {
	profile        *Profile
	next           http.RoundTripper
	retryForbidden bool
}

func (t profileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ObserveToken(req.Context(), strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	response, err := t.next.RoundTrip(req)
	if err != nil {
		return response, err
	}
	forbidden := t.retryForbidden && response.StatusCode == http.StatusForbidden
	if response.StatusCode != http.StatusUnauthorized && !forbidden || t.profile.Kind() == KindAPIKey {
		return response, err
	}
	// A rejected sign-in is dropped either way; only a read is sent again.
	rejected := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !forbidden {
		t.profile.InvalidateAPI(rejected)
	}
	if !forbidden && !readOnlyRequest(req) || req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return response, nil
	}
	if forbidden {
		t.profile.InvalidateAPI(rejected)
	}
	fresh, err := t.profile.API(req.Context())
	if err != nil {
		response.Body.Close()
		return nil, err
	}
	if fresh.Credential == rejected {
		return response, nil
	}
	if err := fresh.CheckCredential(); err != nil {
		response.Body.Close()
		return nil, err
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
	retry.Header.Set("Authorization", "Bearer "+fresh.Credential)
	ObserveToken(req.Context(), fresh.Credential)
	return t.next.RoundTrip(retry)
}

func readOnlyRequest(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

// retriesUnauthorized marks a transport that owns the read-only credential
// retry policy. General actions must not add a second retry around it; sandbox
// token minting has its own fallback because these transports never replay POSTs.
type retriesUnauthorized interface{ MCPRetriesUnauthorized() }

func clientOwnsRetries(client *api.Client) bool {
	switch client.HTTP.Transport.(type) {
	case profileTransport, retriesUnauthorized:
		return true
	default:
		return false
	}
}
