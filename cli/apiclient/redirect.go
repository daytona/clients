// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apiclient

import "net/http"

// RefuseRedirects is the redirect policy of every CLI HTTP client that sends
// the user's credential: a 3xx is returned to the caller as the response and
// never followed, so neither the credential nor the request body is sent on.
func RefuseRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
