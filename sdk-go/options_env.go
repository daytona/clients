// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"log/slog"
	"net/url"
	"os"
	"strings"
	"sync"
	"unicode"
)

// DefaultAPIURL is the Daytona Cloud endpoint. Only DAYTONA_V2_API_URL overrides it.
const DefaultAPIURL = "https://api.daytona.com"

var legacyURLWarning sync.Once

func (c *clientConfig) resolveEnvironment() error {
	for _, option := range []struct {
		name  string
		value *string
	}{
		{"WithAPIKey", c.apiKey}, {"WithJWTToken", c.jwtToken}, {"WithProjectID", c.projectID},
	} {
		if option.value != nil && *option.value == "" {
			return badRequest(option.name + " requires a non-empty string")
		}
	}
	explicitKey, explicitJWT := c.apiKey != nil, c.jwtToken != nil
	if !explicitJWT && !explicitKey {
		c.apiKey = nonBlankEnv("DAYTONA_API_KEY")
		c.jwtToken = nonBlankEnv("DAYTONA_JWT_TOKEN")
	}
	if c.projectID == nil {
		c.projectID = nonBlankEnv("DAYTONA_PROJECT_ID")
	}
	if err := c.checkCredentials(explicitKey, explicitJWT); err != nil {
		return err
	}
	switch {
	case c.apiKey == nil && c.jwtToken == nil:
		return newSDKError("UNAUTHORIZED", 401,
			"configure authentication with WithAPIKey or WithJWTToken (or DAYTONA_API_KEY / DAYTONA_JWT_TOKEN)")
	case c.apiKey != nil && c.jwtToken != nil:
		return badRequest(
			"configure exactly one of WithAPIKey or WithJWTToken (or DAYTONA_API_KEY / DAYTONA_JWT_TOKEN)")
	case c.jwtToken != nil && c.projectID == nil:
		return badRequest("JWT authentication requires WithProjectID or DAYTONA_PROJECT_ID")
	}
	c.baseURL = strings.TrimRight(ambientText(os.Getenv("DAYTONA_V2_API_URL")), "/")
	if c.baseURL == "" {
		c.baseURL = DefaultAPIURL
	}
	_, err := parseHTTPBase(c.baseURL)
	return err
}

// checkCredentials trims surrounding HTTP whitespace (space, tab, CR, LF) from
// an explicit credential, as nonBlankEnv trims an ambient one, so a key read
// from a file with its trailing newline works. It then refuses a credential no
// header can carry ("Authorization: Bearer <credential>"), before any request
// and in a message without its value.
func (c *clientConfig) checkCredentials(explicitKey, explicitJWT bool) error {
	for _, credential := range []struct {
		field       **string
		explicit    bool
		option, env string
	}{
		{&c.apiKey, explicitKey, "WithAPIKey", "DAYTONA_API_KEY"},
		{&c.jwtToken, explicitJWT, "WithJWTToken", "DAYTONA_JWT_TOKEN"},
	} {
		if *credential.field == nil {
			continue
		}
		value := **credential.field
		name := credential.env
		if credential.explicit {
			name = credential.option
			value = strings.Trim(value, " \t\r\n")
			if value == "" {
				return badRequest(name + " must not be blank")
			}
			*credential.field = &value
		}
		if err := headerText(value, name); err != nil {
			return err
		}
	}
	return nil
}

func nonBlankEnv(name string) *string {
	value := ambientText(os.Getenv(name))
	if value == "" {
		return nil
	}
	return &value
}

func warnLegacyURL(logger *slog.Logger) {
	value := strings.TrimRight(ambientText(os.Getenv("DAYTONA_API_URL")), "/")
	if value == "" {
		return
	}
	if parsed, err := url.Parse(value); err == nil {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		value = parsed.String()
	}
	if value == DefaultAPIURL || value == "https://app.daytona.io/api" {
		return
	}
	legacyURLWarning.Do(func() {
		logger.Warn("DAYTONA_API_URL is set, but SDK 2.x ignores it and connects to Daytona Cloud " +
			"(DAYTONA_V2_API_URL selects the v2 endpoint). For a custom API URL, stay on SDK 0.x.")
	})
}

// ambientText trims a DAYTONA_* environment value the same way in every SDK:
// Python's whitespace set (str.isspace) and U+FEFF, the byte order mark an
// editor or a file read can leave in front of a value, from both ends.
func ambientText(value string) string {
	return strings.TrimFunc(value, isAmbientTrim)
}

func isAmbientTrim(r rune) bool {
	switch {
	case r == '\uFEFF', r >= 0x1C && r <= 0x1F:
		return true
	default:
		return unicode.IsSpace(r)
	}
}
