// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"errors"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/require"
)

type countingTransport struct{ requests atomic.Int64 }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.requests.Add(1)
	return nil, errors.New("unexpected request")
}

func TestAPIRequestRefusesAPlainHTTPRegionalBase(t *testing.T) {
	t.Parallel()
	// Given a regional copy of an https home client whose base, from the
	// API, uses plain http for a public host.
	transport := &countingTransport{}
	home := api.New("https://api.example", "test-api-key", "test")
	home.HTTP = &http.Client{Transport: transport}
	call := apiRequest{
		op:     apiindex.Operation{Method: http.MethodGet, Path: "/sandboxes"},
		params: parameters{path: "/sandboxes", query: url.Values{}},
		client: home.WithBaseURL("http://192.0.2.1"),
	}

	// When the API tool sends its request.
	response, err := call.send(t.Context())

	// Then it fails with the regional-URL error and nothing reaches the wire.
	require.Nil(t, response)
	require.ErrorContains(t, err, "regional API URL that does not use https")
	require.NotContains(t, err.Error(), "192.0.2.1")
	require.NotContains(t, err.Error(), "test-api-key")
	require.Zero(t, transport.requests.Load())
	require.False(t, call.sent)
}
