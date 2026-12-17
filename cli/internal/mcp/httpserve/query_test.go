// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseQueryConnectionSelection(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  ConnectionOptions
	}{
		{"", ConnectionOptions{}},
		{"project=project-a", ConnectionOptions{Project: "project-a"}},
		{"sandbox=sandbox-b", ConnectionOptions{Sandbox: "sandbox-b"}},
		{"api_writes=0", ConnectionOptions{}},
		{"api_writes=1", ConnectionOptions{APIWrites: true}},
		{"project=project-a&api_writes=1", ConnectionOptions{Project: "project-a", APIWrites: true}},
		{"api=1", ConnectionOptions{}},
		{"api=0", ConnectionOptions{NoAPI: true}},
		{"api=0&api_writes=0", ConnectionOptions{NoAPI: true}},
		{"api=1&api_writes=1", ConnectionOptions{APIWrites: true}},
		{"project=project-a&api=0", ConnectionOptions{Project: "project-a", NoAPI: true}},
		{"project=project-a&sandbox=sandbox-b", ConnectionOptions{Project: "project-a", Sandbox: "sandbox-b"}},
		{"project=UUID_123.abc", ConnectionOptions{Project: "UUID_123.abc"}},
		{"sandbox=018fdbf0-6b01-7891-8b2a-0123456789ab", ConnectionOptions{Sandbox: "018fdbf0-6b01-7891-8b2a-0123456789ab"}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			// Given.
			query, err := url.ParseQuery(tc.query)
			require.NoError(t, err)

			// When.
			got, err := ParseQuery(query)

			// Then.
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestParseQueryRefusesAmbiguousOrInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct {
		query, parameter string
	}{
		{"unknown=secret", "unknown"},
		{"token=secret", "token"},
		{"api_key=secret", "api_key"},
		{"Project=project-a", "Project"},
		{"=value", ""},
		{"project", "project"},
		{"project=", "project"},
		{"sandbox=", "sandbox"},
		{"api_writes=", "api_writes"},
		{"project=project-a&project=project-a", "project"},
		{"sandbox=sandbox-a&sandbox=sandbox-b", "sandbox"},
		{"api_writes=1&api_writes=0", "api_writes"},
		{"api_writes=true", "api_writes"},
		{"api_writes=false", "api_writes"},
		{"api_writes=01", "api_writes"},
		{"api_writes=1.0", "api_writes"},
		{"api_writes=2", "api_writes"},
		{"api_writes=-1", "api_writes"},
		{"api_writes=%201", "api_writes"},
		{"api_writes=1&sandbox=sandbox-a", "api_writes"},
		{"api_writes=0&sandbox=sandbox-a", "api_writes"},
		{"api=", "api"},
		{"api=2", "api"},
		{"api=false", "api"},
		{"api=0&api=1", "api"},
		{"api=0&sandbox=sandbox-a", "api"},
		{"api=1&sandbox=sandbox-a", "api"},
		{"api=0&api_writes=1", "api_writes"},
		{"project=%20", "project"},
		{"sandbox=%09", "sandbox"},
		{"project=%00", "project"},
		{"project=a+b", "project"},
		{"project=%7B%7D", "project"},
		{"sandbox=%5B%5D", "sandbox"},
		{"sandbox=..", "sandbox"},
		{"sandbox=.", "sandbox"},
		{"sandbox=../other", "sandbox"},
		{"sandbox=s1%2Fs2", "sandbox"},
		{"sandbox=s1%5Cs2", "sandbox"},
		{"sandbox=s1%3Fx=y", "sandbox"},
		{"sandbox=s1%23fragment", "sandbox"},
		{"sandbox=%FF", "sandbox"},
		{"project=project-a&sandbox=ok&unknown=value", "unknown"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			// Given: URL syntax is valid, but its connection configuration is not.
			query, err := url.ParseQuery(tc.query)
			require.NoError(t, err)

			// When.
			got, err := ParseQuery(query)

			// Then: no partially selected project or tools can escape on error.
			require.Equal(t, ConnectionOptions{}, got)
			var local *ConfigurationError
			require.ErrorAs(t, err, &local)
			require.Equal(t, tc.parameter, local.Parameter)
			require.NotEmpty(t, local.Problem)
			require.NotEmpty(t, local.Error())
			require.NotContains(t, local.Error(), "secret")
		})
	}
}

func TestParseQueryRefusesMissingValuesInDecodedMap(t *testing.T) {
	for _, values := range [][]string{nil, {}} {
		// Given: callers can construct a url.Values with no value for a key.
		query := url.Values{"project": values}

		// When.
		got, err := ParseQuery(query)

		// Then.
		require.Equal(t, ConnectionOptions{}, got)
		var local *ConfigurationError
		require.ErrorAs(t, err, &local)
		require.Equal(t, "project", local.Parameter)
	}
}
