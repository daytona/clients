// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/daytona/clients/sdk-go/pkg/errors"
	toolbox "github.com/daytona/clients/toolbox-api-client-go"
)

// refusedToolboxURL is the message of a toolbox URL from the API that the
// client refuses; it names neither the URL nor a credential.
const refusedToolboxURL = "The toolbox URL the API returned for this sandbox is not a usable https URL; " +
	"plain http is accepted only for a loopback host or when the client's API URL uses http"

// refusedAnalyticsURL is the message of an analytics API URL from the API that
// the client refuses; it names neither the URL nor a credential.
const refusedAnalyticsURL = "The analytics API URL the API returned is not a usable https URL; " +
	"plain http is accepted only for a loopback host or when the client's API URL uses http"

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

// apiSuppliedURLAllowed reports whether the client may send its credential to
// raw, a URL the API returned (a toolbox proxy URL, the analytics API URL),
// checked exactly as given: no ASCII control character, no backslash, no
// leading or trailing space, a host, and https, or plain http to a loopback
// host (localhost, 127.0.0.1, [::1], as written, case aside) or when the
// client's own API URL apiURL is plain http. The TypeScript, Python, Ruby and
// Java SDKs apply the same rule.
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

// refusedToolboxTransport fails every request, before anything is sent, for a
// toolbox client whose URL the client refused. The sandbox's metadata stays
// usable.
type refusedToolboxTransport struct{}

func (refusedToolboxTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	return nil, errors.NewDaytonaError(refusedToolboxURL, 0, nil)
}

var refusedToolboxHTTPClient = &http.Client{Transport: refusedToolboxTransport{}}

// toolboxHTTPClient is the HTTP client for toolbox calls to proxyURL: the
// client's own, or one that refuses every request when proxyURL may not be
// used.
func (c *Client) toolboxHTTPClient(proxyURL string) *http.Client {
	if !apiSuppliedURLAllowed(proxyURL, c.apiURL) {
		return refusedToolboxHTTPClient
	}
	return c.httpClient
}

// toolboxServerURL is the toolbox URL of cfg for a request built by hand, or
// the refusal when the client refused it.
func toolboxServerURL(cfg *toolbox.Configuration) (string, error) {
	if cfg.HTTPClient != nil {
		if _, refused := cfg.HTTPClient.Transport.(refusedToolboxTransport); refused {
			return "", errors.NewDaytonaError(refusedToolboxURL, 0, nil)
		}
	}
	if len(cfg.Servers) == 0 {
		return "", errors.NewDaytonaError("Toolbox client is not configured", 0, nil)
	}
	return cfg.Servers[0].URL, nil
}

// noRedirects stops an HTTP client at the first response: every SDK request
// carries the caller's credential.
func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
