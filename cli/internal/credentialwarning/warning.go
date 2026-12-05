// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package credentialwarning

import (
	"fmt"
	"io"
	"regexp"
	"strings"
)

const message = "A sandbox environment variable may contain a raw API key, token, password, or other secret. Raw environment values are readable by sandbox code and may be persisted. Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. https://www.daytona.io/docs/en/secrets/"

// Warn writes one redacted warning when the structured environment contains a likely raw credential.
func Warn(stderr io.Writer, env map[string]string) {
	for name, value := range env {
		if isRawCredential(name, value) {
			fmt.Fprintln(stderr, "Warning: "+message)
			return
		}
	}
}

var credentialFormat = regexp.MustCompile(`^(?:(?:sk-|ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|glpat-|npm_|sk_live_|sk_test_|rk_live_|rk_test_|xoxb-|xoxp-|xoxa-|xoxr-|xoxs-|xapp-|AIza|ya29\.)[A-Za-z0-9_.-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|(?:dtn_|dtno_|dtnv_)(?:[a-f0-9]{32}|[a-f0-9]{64})|dtni_[A-Za-z0-9_-]{43}|eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})$`)

func isRawCredential(name, value string) bool {
	value = strings.TrimSpace(value)
	if credentialExempt(value) {
		return false
	}
	if recognizableCredential(value) {
		return true
	}
	if isURL, raw := credentialURL(value); isURL {
		return raw
	}
	for _, prefix := range []string{"/", "./", "../", "~/", "\\", ".\\", "..\\", "~\\"} {
		if strings.HasPrefix(value, prefix) {
			return false
		}
	}
	if len(value) >= 3 && asciiLetter(value[0]) && value[1] == ':' && (value[2] == '/' || value[2] == '\\') {
		return false
	}
	return credentialName(name)
}

func credentialExempt(value string) bool {
	if value == "" || strings.HasPrefix(value, "dtn_secret_") || strings.HasPrefix(value, "dtns_") || strings.HasPrefix(value, "rlps_") {
		return true
	}
	for _, dummy := range []string{"test", "dummy", "placeholder", "your-api-key", "your_api_key", "changeme"} {
		if asciiEqualFold(value, dummy) {
			return true
		}
	}
	return false
}

func recognizableCredential(value string) bool {
	for _, prefix := range []string{"sk-ant-", "sk-or-v1-"} {
		if len(value) > len(prefix) && strings.HasPrefix(value, prefix) {
			return true
		}
	}
	if credentialFormat.MatchString(value) {
		return true
	}
	if !strings.Contains(value, "-----BEGIN ") {
		return false
	}
	for _, frame := range [][2]string{
		{"-----BEGIN " + "PRIVATE KEY" + "-----", "-----END " + "PRIVATE KEY" + "-----"},
		{"-----BEGIN " + "RSA PRIVATE KEY" + "-----", "-----END " + "RSA PRIVATE KEY" + "-----"},
		{"-----BEGIN " + "EC PRIVATE KEY" + "-----", "-----END " + "EC PRIVATE KEY" + "-----"},
		{"-----BEGIN " + "DSA PRIVATE KEY" + "-----", "-----END " + "DSA PRIVATE KEY" + "-----"},
		{"-----BEGIN " + "OPENSSH PRIVATE KEY" + "-----", "-----END " + "OPENSSH PRIVATE KEY" + "-----"},
		{"-----BEGIN " + "ENCRYPTED PRIVATE KEY" + "-----", "-----END " + "ENCRYPTED PRIVATE KEY" + "-----"},
		{"-----BEGIN " + "PGP PRIVATE KEY BLOCK" + "-----", "-----END " + "PGP PRIVATE KEY BLOCK" + "-----"},
	} {
		begin, end := frame[0], frame[1]
		rest := value
		for {
			start := strings.Index(rest, begin)
			if start < 0 {
				break
			}
			rest = rest[start+len(begin):]
			finish := strings.Index(rest, end)
			if finish < 0 {
				break
			}
			if strings.TrimSpace(rest[:finish]) != "" {
				return true
			}
			rest = rest[finish+len(end):]
		}
	}
	return false
}

func credentialURL(value string) (bool, bool) {
	scheme := strings.Index(value, "://")
	if scheme < 1 || !asciiLetter(value[0]) {
		return false, false
	}
	for i := 1; i < scheme; i++ {
		c := value[i]
		if !asciiAlphanumeric(c) && c != '+' && c != '.' && c != '-' {
			return false, false
		}
	}
	rest := value[scheme+3:]
	if fragment := strings.IndexByte(rest, '#'); fragment >= 0 {
		rest = rest[:fragment]
	}
	authority := rest
	if end := strings.IndexAny(authority, "/?"); end >= 0 {
		authority = authority[:end]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		candidate := authority[:at]
		if colon := strings.IndexByte(candidate, ':'); colon >= 0 {
			candidate = candidate[colon+1:]
		}
		if !credentialExempt(strings.TrimSpace(candidate)) {
			return true, true
		}
	}
	if question := strings.IndexByte(rest, '?'); question >= 0 {
		query := rest[question+1:]
		for query != "" {
			component, remaining, _ := strings.Cut(query, "&")
			query = remaining
			name, candidate, supplied := strings.Cut(component, "=")
			candidate = strings.TrimSpace(candidate)
			if supplied && !credentialExempt(candidate) && (recognizableCredential(candidate) || credentialName(name) || credentialWord(name, "SIG") || credentialWord(name, "SIGNATURE")) {
				return true, true
			}
		}
	}
	return true, false
}

func credentialName(name string) bool {
	last := len(name)
	for last > 0 && asciiAlphanumeric(name[last-1]) {
		last--
	}
	if last > 0 {
		for _, metadata := range []string{"ID", "NAME", "TYPE", "METHOD", "SCHEME", "TTL", "PATH", "FILE", "FILENAME", "DIR", "DIRECTORY", "URL", "URI", "ENDPOINT", "HOST", "DOMAIN", "PORT", "COUNT", "LENGTH", "SIZE", "LIMIT", "ENABLED", "DISABLED", "REQUIRED", "PRESENT", "EXISTS", "FORMAT", "ALGORITHM", "VERSION", "EXPIRY", "EXPIRES", "DURATION", "TIMEOUT", "PREFIX", "SUFFIX", "REF", "REFERENCE", "ARN", "POLICY", "SECURE", "HTTPONLY", "SAMESITE"} {
			if asciiEqualFold(name[last:], metadata) {
				return false
			}
		}
	}
	if len(name) >= 3 && asciiEqualFold(name[len(name)-3:], "KEY") {
		prefix := name[:len(name)-3]
		for len(prefix) > 0 && !asciiAlphanumeric(prefix[len(prefix)-1]) {
			prefix = prefix[:len(prefix)-1]
		}
		for _, public := range []string{"PUBLIC", "PUBLISHABLE"} {
			if len(prefix) >= len(public) && asciiEqualFold(prefix[len(prefix)-len(public):], public) {
				return false
			}
		}
	}
	for _, word := range []string{"KEY", "SECRET", "TOKEN", "PASSWORD", "PASSWD", "PASSPHRASE", "PASS", "PWD", "CREDENTIAL", "CREDENTIALS", "AUTH", "AUTHORIZATION", "COOKIE"} {
		if credentialWord(name, word) {
			return true
		}
	}
	for _, suffix := range []string{"APIKEY", "ACCESSKEY", "SECRETKEY", "PRIVATEKEY", "SIGNINGKEY", "ENCRYPTIONKEY", "MASTERKEY", "SSHKEY", "PASSWORD", "PASSWD", "PASSPHRASE", "SECRET", "TOKEN", "CREDENTIAL", "CREDENTIALS", "AUTH", "AUTHORIZATION"} {
		if len(name) >= len(suffix) && asciiEqualFold(name[len(name)-len(suffix):], suffix) {
			return true
		}
	}
	return false
}

func credentialWord(name, word string) bool {
	for start := 0; start < len(name); {
		if !asciiAlphanumeric(name[start]) {
			start++
			continue
		}
		end := start + 1
		for end < len(name) && asciiAlphanumeric(name[end]) {
			end++
		}
		if asciiEqualFold(name[start:end], word) {
			return true
		}
		start = end
	}
	return false
}

func asciiEqualFold(value, other string) bool {
	if len(value) != len(other) {
		return false
	}
	for i := range len(value) {
		a, b := value[i], other[i]
		if a >= 'a' && a <= 'z' {
			a -= 'a' - 'A'
		}
		if b >= 'a' && b <= 'z' {
			b -= 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func asciiLetter(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func asciiAlphanumeric(c byte) bool {
	return asciiLetter(c) || c >= '0' && c <= '9'
}
