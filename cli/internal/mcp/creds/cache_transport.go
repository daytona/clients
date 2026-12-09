// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"net/http"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type boundedTransport struct{ next http.RoundTripper }

func (t boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	response.Body = sandboxtools.LimitBody(response.Body, 8<<20)
	return response, nil
}
