// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package credname decides which property names may hold a credential. The
// MCP API tools' response filter and the API index generator (hack/mcpgen)
// both use it, so the two always agree.
package credname

import (
	"slices"
	"strings"
	"unicode"
)

// Fragments match anywhere in a name, once its separators are removed and it
// is lowercased: "access_token", "AccessToken" and "access-token" all contain
// "token".
var Fragments = []string{
	"token", "signature", "password", "secret", "credential", "key", "url",
	"authorization", "cookie", "session", "bearer", "connectionstring",
}

// Words match only a whole word of a name, so short ones do not match inside
// unrelated words: "otp" matches "otp_code" but not "rootPath".
var Words = []string{"cert", "certs", "certificate", "certificates", "jwt", "jwts", "dsn", "otp"}

// Matches reports whether a property of this name may hold a credential.
func Matches(name string) bool {
	words := split(name)
	joined := strings.Join(words, "")
	for _, fragment := range Fragments {
		if strings.Contains(joined, fragment) {
			return true
		}
	}
	for _, word := range words {
		if slices.Contains(Words, word) {
			return true
		}
	}
	return false
}

// split returns a name's lowercase words: it breaks at every character that is
// not a letter or a digit, at a lowercase or digit to uppercase change
// ("tlsCert"), and before the last capital of an acronym ("JWTToken").
func split(name string) []string {
	var words []string
	var word []rune
	runes := []rune(name)
	flush := func() {
		if len(word) > 0 {
			words = append(words, strings.ToLower(string(word)))
			word = word[:0]
		}
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(word) > 0 {
			previous := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(previous) || unicode.IsDigit(previous) || (unicode.IsUpper(previous) && nextLower) {
				flush()
			}
		}
		word = append(word, r)
	}
	flush()
	return words
}
