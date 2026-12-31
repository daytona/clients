// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"errors"
	"net/url"
	"strings"
)

// errRefusedToolboxURL is returned for a toolbox URL from the API that the CLI
// refuses; it names neither the URL nor a credential.
var errRefusedToolboxURL = errors.New("the toolbox URL the API returned for this sandbox is not a usable https URL; " +
	"plain http is accepted only for a loopback host or when the CLI's API URL uses http")

// writtenLoopbackHost reports whether the host of raw, as written after
// scheme:// and any userinfo (case aside), is localhost, 127.0.0.1 or [::1].
// net/url accepts the same text, so the two readings agree.
func writtenLoopbackHost(raw string) bool {
	rest := raw[strings.Index(raw, "//")+2:]
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	host := rest
	if strings.HasPrefix(rest, "[") {
		if i := strings.Index(rest, "]"); i >= 0 {
			host = rest[:i+1]
		}
	} else if i := strings.Index(rest, ":"); i >= 0 {
		host = rest[:i]
	}
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "[::1]":
		return true
	}
	return false
}

// apiSuppliedURLAllowed reports whether the CLI may send its credential to raw,
// a toolbox proxy URL the API returned, checked exactly as given: no ASCII
// control character, no backslash, no leading or trailing space, a host, and
// https, or plain http to a loopback host (localhost, 127.0.0.1, [::1], as
// written, case aside) or when the CLI's own API URL apiURL is plain http.
// The 0.x SDKs apply the same rule.
func apiSuppliedURLAllowed(raw, apiURL string) bool {
	// A backslash makes URL parsers disagree on the host, so it is refused anywhere.
	if strings.HasPrefix(raw, " ") || strings.HasSuffix(raw, " ") || strings.Contains(raw, `\`) ||
		strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return false
	}
	target, err := url.Parse(raw)
	if err != nil || target.Hostname() == "" || !strings.Contains(raw, "//") {
		return false
	}
	switch strings.ToLower(target.Scheme) {
	case "https":
		return true
	case "http":
	default:
		return false
	}
	if writtenLoopbackHost(raw) {
		return true
	}
	api, err := url.Parse(apiURL)
	return err == nil && strings.EqualFold(api.Scheme, "http")
}
