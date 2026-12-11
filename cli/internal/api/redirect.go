// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"net/http"

	"github.com/daytona/clients/cli/internal/cerr"
)

// RefuseRedirect is the redirect policy of every HTTP client the CLI uses,
// as in the SDKs: a 3xx answer is returned as the response, never followed,
// and the caller turns it into RedirectError.
func RefuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// NoRedirects returns a shallow copy of hc (a new client when hc is nil)
// that follows no redirect.
func NoRedirects(hc *http.Client) *http.Client {
	var cp http.Client
	if hc != nil {
		cp = *hc
	}
	cp.CheckRedirect = RefuseRedirect
	return &cp
}

// IsRedirect reports whether status is a 3xx.
func IsRedirect(status int) bool {
	return status >= 300 && status < 400
}

// RedirectError is the error for a 3xx answer to method target. It carries
// the status (as an *APIError) and is reported as the CLI's own; the body and
// the Location header are never read, so a signed URL never reaches the
// output.
func RedirectError(method, target string, status int) *cerr.Error {
	ae := &APIError{Status: status, Method: method, Path: target, Message: "unexpected redirect (the CLI does not follow redirects)"}
	return cerr.Wrap(cerr.ExitFailure, ae, "%s %s: HTTP %d: unexpected redirect (the CLI does not follow redirects)", method, target, status).
		WithSource(cerr.SourceCLI)
}
