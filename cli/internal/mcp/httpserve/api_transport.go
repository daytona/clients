// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"errors"
	"net/http"
	"time"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/relay"
)

type apiTransportFactory struct {
	base   http.RoundTripper
	secret string
	now    func() time.Time
}

func (f apiTransportFactory) forBase(base string) http.RoundTripper {
	if f.secret == "" {
		return TraceTransport{Base: f.base}
	}
	signer, err := relay.NewTransport(f.base, relay.Config{
		SecretHex: f.secret, APIBaseURLs: []string{base}, Now: f.now,
	})
	if err != nil {
		return rejectedTransport{err}
	}
	return TraceTransport{Base: callerTransport{signer}}
}

type rejectedTransport struct{ err error }

func (t rejectedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body != nil {
		return nil, errors.Join(t.err, request.Body.Close())
	}
	return nil, t.err
}

type callerTransport struct{ next http.RoundTripper }

func (t callerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if caller := creds.CallerAddress(request.Context()); caller.IsValid() {
		return t.next.RoundTrip(request.WithContext(relay.WithCaller(request.Context(), caller)))
	}
	return t.next.RoundTrip(request)
}
