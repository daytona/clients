// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
)

const rawEnvWarningMessage = "A sandbox environment variable may contain a raw API key, token, password, " +
	"or other secret. Raw environment values are readable by sandbox code and may be persisted. " +
	"Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; " +
	"otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. " +
	"https://www.daytona.io/docs/en/secrets/"

func warnRawCredentialEnv(ctx context.Context, logger *slog.Logger, env map[string]string) {
	for name, value := range env {
		if rawCredentialEnvValue(name, value) {
			logger.WarnContext(ctx, rawEnvWarningMessage)
			return
		}
	}
}

var (
	rawCredentialFormat = regexp.MustCompile(`^(?:(?:sk-|ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|glpat-|npm_|` +
		`sk_live_|sk_test_|rk_live_|rk_test_|xoxb-|xoxp-|xoxa-|xoxr-|xoxs-|xapp-|AIza|ya29\.)` +
		`[A-Za-z0-9_.-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|` +
		`(?:dtn_|dtno_|dtnv_)(?:[a-f0-9]{32}|[a-f0-9]{64})|dtni_[A-Za-z0-9_-]{43}|` +
		`eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})$`)
	rawCredentialURLScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
)

func rawCredentialEnvValue(name, value string) bool {
	value = strings.TrimSpace(value)
	if rawCredentialExempt(value) {
		return false
	}
	if rawCredentialRecognizable(value) {
		return true
	}
	if scheme := rawCredentialURLScheme.FindString(value); scheme != "" {
		return rawCredentialURL(value[len(scheme):])
	}
	for _, prefix := range []string{"/", "./", "../", "~/", "\\", ".\\", "..\\", "~\\"} {
		if strings.HasPrefix(value, prefix) {
			return false
		}
	}
	if len(value) >= 3 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) &&
		value[1] == ':' && (value[2] == '/' || value[2] == '\\') {
		return false
	}
	return rawCredentialName(name)
}

func rawCredentialExempt(value string) bool {
	if value == "" || strings.HasPrefix(value, "dtn_secret_") ||
		strings.HasPrefix(value, "dtns_") || strings.HasPrefix(value, "rlps_") {
		return true
	}
	for _, dummy := range []string{"test", "dummy", "placeholder", "your-api-key", "your_api_key", "changeme"} {
		if strings.EqualFold(value, dummy) {
			return true
		}
	}
	return false
}

func rawCredentialRecognizable(value string) bool {
	for _, prefix := range []string{"sk-ant-", "sk-or-v1-"} {
		if len(value) > len(prefix) && strings.HasPrefix(value, prefix) {
			return true
		}
	}
	if rawCredentialFormat.MatchString(value) {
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
		remaining := value
		for {
			_, body, found := strings.Cut(remaining, frame[0])
			if !found {
				break
			}
			content, rest, complete := strings.Cut(body, frame[1])
			if !complete {
				break
			}
			if strings.TrimSpace(content) != "" {
				return true
			}
			remaining = rest
		}
	}
	return false
}

func rawCredentialName(name string) bool {
	last := len(name)
	for last > 0 && rawCredentialAlphanumeric(name[last-1]) {
		last--
	}
	if last > 0 {
		for _, metadata := range []string{
			"ID", "NAME", "TYPE", "METHOD", "SCHEME", "TTL", "PATH", "FILE", "FILENAME", "DIR", "DIRECTORY",
			"URL", "URI", "ENDPOINT", "HOST", "DOMAIN", "PORT", "COUNT", "LENGTH", "SIZE", "LIMIT",
			"ENABLED", "DISABLED", "REQUIRED", "PRESENT", "EXISTS", "FORMAT", "ALGORITHM", "VERSION",
			"EXPIRY", "EXPIRES", "DURATION", "TIMEOUT", "PREFIX", "SUFFIX", "REF", "REFERENCE", "ARN",
			"POLICY", "SECURE", "HTTPONLY", "SAMESITE",
		} {
			if rawCredentialASCIIEqual(name[last:], metadata) {
				return false
			}
		}
	}
	if len(name) >= 3 && rawCredentialASCIIEqual(name[len(name)-3:], "KEY") {
		before := name[:len(name)-3]
		for len(before) > 0 && !rawCredentialAlphanumeric(before[len(before)-1]) {
			before = before[:len(before)-1]
		}
		if rawCredentialASCIISuffix(before, "PUBLIC") || rawCredentialASCIISuffix(before, "PUBLISHABLE") {
			return false
		}
	}
	for _, ending := range []string{
		"APIKEY", "ACCESSKEY", "SECRETKEY", "PRIVATEKEY", "SIGNINGKEY", "ENCRYPTIONKEY", "MASTERKEY", "SSHKEY",
		"PASSWORD", "PASSWD", "PASSPHRASE", "SECRET", "TOKEN", "CREDENTIAL", "CREDENTIALS", "AUTH", "AUTHORIZATION",
	} {
		if rawCredentialASCIISuffix(name, ending) {
			return true
		}
	}
	return rawCredentialNameWord(name, []string{
		"KEY", "SECRET", "TOKEN", "PASSWORD", "PASSWD", "PASSPHRASE", "PASS", "PWD",
		"CREDENTIAL", "CREDENTIALS", "AUTH", "AUTHORIZATION", "COOKIE",
	})
}

func rawCredentialNameWord(name string, words []string) bool {
	for start := 0; start < len(name); {
		end := start
		for end < len(name) && rawCredentialAlphanumeric(name[end]) {
			end++
		}
		if end > start {
			for _, word := range words {
				if rawCredentialASCIIEqual(name[start:end], word) {
					return true
				}
			}
		}
		start = end + 1
	}
	return false
}

func rawCredentialASCIIEqual(value, upper string) bool {
	if len(value) != len(upper) {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c != upper[i] {
			return false
		}
	}
	return true
}

func rawCredentialASCIISuffix(value, upper string) bool {
	return len(value) >= len(upper) && rawCredentialASCIIEqual(value[len(value)-len(upper):], upper)
}

func rawCredentialAlphanumeric(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func rawCredentialURL(value string) bool {
	value, _, _ = strings.Cut(value, "#")
	authority := value
	if end := strings.IndexAny(authority, "/?"); end >= 0 {
		authority = authority[:end]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		candidate := authority[:at]
		if _, password, found := strings.Cut(candidate, ":"); found {
			candidate = password
		}
		candidate = strings.TrimSpace(candidate)
		if !rawCredentialExempt(candidate) {
			return true
		}
	}
	_, query, _ := strings.Cut(value, "?")
	for query != "" {
		var component string
		component, query, _ = strings.Cut(query, "&")
		name, candidate, found := strings.Cut(component, "=")
		candidate = strings.TrimSpace(candidate)
		if found && !rawCredentialExempt(candidate) &&
			(rawCredentialName(name) ||
				rawCredentialNameWord(name, []string{"SIG", "SIGNATURE"}) ||
				rawCredentialRecognizable(candidate)) {
			return true
		}
	}
	return false
}
