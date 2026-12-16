// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/daytona/clients/sdk-go/pkg/errors"
)

// pathSegment encodes an id for a hand-built toolbox URL as exactly one path
// segment: every byte except A-Z a-z 0-9 - . _ ~ is percent-encoded (`/`,
// `?`, `#` and `%` included, space as %20), so the id cannot add segments, a
// query or a fragment. An
// id that is empty or whitespace only, is "." or ".." (URL resolution would
// drop or collapse it) or is not valid UTF-8 is rejected with a 400-class
// error (errors.ErrBadRequest) before any request is made.
func pathSegment(value, name string) (string, error) {
	if isBlankID(value) {
		return "", errors.NewDaytonaError(fmt.Sprintf("%s must be a non-empty string", name), http.StatusBadRequest, nil)
	}
	if value == "." || value == ".." {
		return "", errors.NewDaytonaError(fmt.Sprintf("%s must not be '.' or '..'", name), http.StatusBadRequest, nil)
	}
	if !utf8.ValidString(value) {
		return "", errors.NewDaytonaError(fmt.Sprintf("%s must be valid UTF-8", name), http.StatusBadRequest, nil)
	}
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20"), nil
}

// pySpace is Python's str.isspace() set, the whitespace rule every Daytona SDK
// uses for blank ids (unicode.IsSpace differs: it omits U+001C-U+001F).
var pySpace = map[rune]bool{
	0x09: true, 0x0a: true, 0x0b: true, 0x0c: true, 0x0d: true, 0x1c: true, 0x1d: true, 0x1e: true,
	0x1f: true, 0x20: true, 0x85: true, 0xa0: true, 0x1680: true, 0x2000: true, 0x2001: true,
	0x2002: true, 0x2003: true, 0x2004: true, 0x2005: true, 0x2006: true, 0x2007: true, 0x2008: true,
	0x2009: true, 0x200a: true, 0x2028: true, 0x2029: true, 0x202f: true, 0x205f: true, 0x3000: true,
}

// isBlankID reports whether value is empty or made only of pySpace characters.
func isBlankID(value string) bool {
	for _, r := range value {
		if !pySpace[r] {
			return false
		}
	}
	return true
}
