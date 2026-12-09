// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay

import (
	"net/url"
	"strings"
)

// requestTarget preserves percent spelling, encoded slashes and query order.
// Reject the forms a WHATWG intermediary would rewrite rather than signing a
// different route. In particular, its search getter drops a bare trailing '?'.
func requestTarget(u *url.URL) (string, error) {
	if len(u.Path)+len(u.RawPath)+len(u.RawQuery) > 64*1024 {
		return "", ErrTarget
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if (u.RawPath != "" && u.RawPath != path) || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
		!stableComponent(path, true) || !stableComponent(u.RawQuery, false) ||
		(u.ForceQuery && u.RawQuery == "") {
		return "", ErrTarget
	}
	for segment := range strings.SplitSeq(path, "/") {
		dots := strings.ReplaceAll(strings.ToLower(segment), "%2e", ".")
		if dots == "." || dots == ".." {
			return "", ErrTarget
		}
	}
	if u.RawQuery != "" {
		return path + "?" + u.RawQuery, nil
	}
	return path, nil
}

func stableComponent(raw string, path bool) bool {
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b <= ' ' || b >= 0x7f || strings.ContainsRune("\"#<>", rune(b)) {
			return false
		}
		if (path && strings.ContainsRune("\\?`{}", rune(b))) || (!path && b == '\'') {
			return false
		}
		if b == '%' {
			if i+2 >= len(raw) || !hexDigit(raw[i+1]) || !hexDigit(raw[i+2]) {
				return false
			}
			i += 2
		}
	}
	return true
}

func hexDigit(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}
