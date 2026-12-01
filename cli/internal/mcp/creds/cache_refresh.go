// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"net/http"
	"strings"

	"github.com/daytona/clients/cli/internal/api"
)

// profileTransport owns the one read-only authentication retry. It never
// changes the API client's bearer or one-shot flags and never replays writes.
type profileTransport struct {
	profile *Profile
	next    http.RoundTripper
}

func (t profileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(req)
	if err != nil || response.StatusCode != http.StatusUnauthorized || t.profile.Kind() == KindAPIKey {
		return response, err
	}
	if !readOnlyRequest(req) || req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return response, nil
	}
	rejected := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	t.profile.InvalidateAPI(rejected)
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

// retriesUnauthorized marks a transport that already retries a rejected
// derived credential once (the HTTP front end's OAuth transport), so callers
// must not add a second retry around it.
type retriesUnauthorized interface{ MCPRetriesUnauthorized() }

func clientRetries(client *api.Client) bool {
	switch client.HTTP.Transport.(type) {
	case profileTransport, retriesUnauthorized:
		return true
	default:
		return false
	}
}
