// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/url"
	"strings"
)

// refusedToolboxURL is the message of a toolbox URL from the API that the
// client refuses; it names neither the URL nor a credential.
const refusedToolboxURL = "the toolbox URL the API returned for this sandbox is not a usable https URL; " +
	"plain http is accepted only for a loopback host or when the client's API URL uses http"

// refusedPartURL is the message of a build-context part URL the client
// refuses; it names neither the URL nor a credential.
const refusedPartURL = "build context upload response has a part URL that is not a usable https URL; " +
	"plain http is accepted only for a loopback host or when the client's API URL uses http"

// loopbackHost reports whether host (brackets removed) is localhost,
// 127.0.0.1 or ::1, as written, case aside.
func loopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// apiSuppliedURLAllowed reports whether the client may send to raw, a URL the
// API returned (a toolbox proxy URL, a build-context part URL), checked
// exactly as given: no ASCII control character, no backslash (URL parsers
// disagree on the host of such a URL), no leading or trailing space, a host,
// and https, or plain http to a loopback host (as written, case aside) or when
// the client's own API URL apiURL is plain http. The Python and TypeScript
// SDKs apply the same rule.
func apiSuppliedURLAllowed(raw, apiURL string) bool {
	if strings.HasPrefix(raw, " ") || strings.HasSuffix(raw, " ") ||
		strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return false
	}
	target, err := url.Parse(raw)
	if err != nil || target.Hostname() == "" {
		return false
	}
	switch strings.ToLower(target.Scheme) {
	case "https":
		return true
	case "http":
	default:
		return false
	}
	if loopbackHost(target.Hostname()) {
		return true
	}
	api, err := url.Parse(apiURL)
	return err == nil && strings.EqualFold(api.Scheme, "http")
}
