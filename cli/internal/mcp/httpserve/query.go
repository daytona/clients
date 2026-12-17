// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// ConnectionOptions selects the connection's advertised MCP tools and project.
type ConnectionOptions struct {
	Project, Sandbox string
	APIWrites        bool
	// NoAPI (api=0) lists none of the API tools.
	NoAPI bool
}

// ConfigurationError is local configuration feedback, not an authentication
// failure. Pass Error() to server.Options.ConfigurationError for MCP delivery.
// Problem describes the rule without echoing potentially sensitive values.
type ConfigurationError struct {
	Parameter string
	Problem   string
}

func (e *ConfigurationError) Error() string {
	return fmt.Sprintf("%.128s: %s", e.Parameter, e.Problem)
}

// ParseQuery parses already-decoded query parameters. The HTTP caller must first
// check url.ParseQuery's error; URL.Query silently discards malformed parameters.
func ParseQuery(values url.Values) (ConnectionOptions, error) {
	var result ConnectionOptions
	for _, key := range slices.Sorted(maps.Keys(values)) {
		switch key {
		case "project", "sandbox", "api", "api_writes":
		default:
			return ConnectionOptions{}, &ConfigurationError{key, "unknown query parameter"}
		}
		items := values[key]
		if len(items) != 1 {
			return ConnectionOptions{}, &ConfigurationError{key, "must be provided exactly once"}
		}
		value := items[0]
		if value == "" {
			return ConnectionOptions{}, &ConfigurationError{key, "must not be empty"}
		}
		switch key {
		case "api":
			switch value {
			case "0":
				result.NoAPI = true
			case "1":
				result.NoAPI = false
			default:
				return ConnectionOptions{}, &ConfigurationError{key, "must be 0 or 1"}
			}
		case "api_writes":
			switch value {
			case "0":
				result.APIWrites = false
			case "1":
				result.APIWrites = true
			default:
				return ConnectionOptions{}, &ConfigurationError{key, "must be 0 or 1"}
			}
		case "project", "sandbox":
			if len(value) > 256 {
				return ConnectionOptions{}, &ConfigurationError{key, "ID exceeds 256 bytes"}
			}
			if value == "." || value == ".." || strings.IndexFunc(value, func(ch rune) bool {
				return ch != '-' && ch != '_' && ch != '.' &&
					(ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9')
			}) >= 0 {
				return ConnectionOptions{}, &ConfigurationError{key, "must be a nonempty ID using letters, digits, dots, underscores or hyphens"}
			}
			if key == "project" {
				result.Project = value
				if id, err := uuid.Parse(value); err == nil {
					result.Project = id.String()
				}
			} else {
				result.Sandbox = value
			}
		}
	}
	if _, present := values["api_writes"]; present && result.Sandbox != "" {
		return ConnectionOptions{}, &ConfigurationError{"api_writes", "cannot be combined with sandbox"}
	}
	if _, present := values["api"]; present && result.Sandbox != "" {
		return ConnectionOptions{}, &ConfigurationError{"api", "cannot be combined with sandbox"}
	}
	if result.NoAPI && result.APIWrites {
		return ConnectionOptions{}, &ConfigurationError{"api_writes", "cannot be combined with api=0"}
	}
	return result, nil
}
