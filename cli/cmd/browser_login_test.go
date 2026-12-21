// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

// isSignInURL reports whether a line of the CLI's stderr is the one-time
// sign-in URL that browser login prints.
func isSignInURL(line string) bool {
	return strings.HasPrefix(line, "http://127.0.0.1:") && strings.Contains(line, "/start/")
}

// startBrowserLogin plays the browser the CLI opened: it loads the sign-in
// URL, which redirects it to the identity provider's authorization URL. It
// returns the browser, with the cookies it was given, and that URL.
func startBrowserLogin(startURL string) (*http.Client, *url.URL, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, nil, err
	}
	browser := &http.Client{Jar: jar, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := browser.Get(startURL)
	if err != nil {
		return nil, nil, fmt.Errorf("sign-in URL: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		return nil, nil, fmt.Errorf("sign-in URL answered %d, want a redirect", resp.StatusCode)
	}
	authorize, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		return nil, nil, fmt.Errorf("authorization URL: %w", err)
	}
	return browser, authorize, nil
}

// completeBrowserLogin starts the login in a browser and then, as the
// provider would after the user approves, loads the redirect URI with code
// and the state. It returns the authorization URL.
func completeBrowserLogin(startURL, code string) (*url.URL, error) {
	browser, authorize, err := startBrowserLogin(startURL)
	if err != nil {
		return nil, err
	}
	q := authorize.Query()
	resp, err := browser.Get(q.Get("redirect_uri") + "?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(q.Get("state")))
	if err != nil {
		return nil, fmt.Errorf("loopback callback: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("loopback callback answered %d", resp.StatusCode)
	}
	return authorize, nil
}
