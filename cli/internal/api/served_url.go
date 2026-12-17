// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"net/url"
	"strings"

	"github.com/daytona/clients/cli/internal/cerr"
)

// IsLoopbackHost reports whether host (brackets removed) names the local
// machine for the plain-http exception of URLs the API hands out.
func IsLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// ServedURLAllowed reports whether the CLI may send a request to raw, a URL
// the API handed out (a regional API base URL, a toolbox proxy URL, a signed
// file URL, a build-context part URL): https, or plain http when its host is
// a loopback host or when the configured API URL itself uses plain http (a
// local or test deployment). raw is checked exactly as it will be sent, with
// no trimming.
func ServedURLAllowed(raw, configured string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		if IsLoopbackHost(u.Hostname()) {
			return true
		}
		home, err := url.Parse(configured)
		return err == nil && home.Scheme == "http"
	}
	return false
}

// ServedURLError is the error for a URL ServedURLAllowed refuses. It names
// the kind of URL only, never the URL, which may carry a signature.
func ServedURLError(kind string) error {
	return cerr.New(cerr.ExitFailure, "the API returned a %s that does not use https; the CLI sends no request to it", kind).
		WithHint("plain http is used only for a loopback host, or when the configured API URL uses http")
}
