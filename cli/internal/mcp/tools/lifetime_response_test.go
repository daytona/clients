// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLifetimeMaximumRejectsMissingCapBeforeCaching(t *testing.T) {
	for _, test := range []struct {
		name, body string
	}{
		{"missing timeout", `{}`},
		{"null timeout", `{"sandbox_timeout":null}`},
		{"missing maximum", `{"sandbox_timeout":{"ceiling_seconds":86400}}`},
		{"null maximum", `{"sandbox_timeout":{"max_seconds":null}}`},
		{"string maximum", `{"sandbox_timeout":{"max_seconds":"3600"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: a successful response omits or corrupts the consumed limit.
			runtime := testRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, test.body)
			})
			// When.
			_, err := runtime.LifetimeMaximum(t.Context())
			// Then: it is not a usable cap and must not suppress the next read.
			require.Error(t, err)
			_, cached := runtime.Limits.Get("org")
			require.False(t, cached)
		})
	}
}

func TestLifetimeMaximumAcceptsExplicitZero(t *testing.T) {
	// Given: zero is present, not an omitted integer's zero value.
	runtime := testRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":0}}`)
	})
	// When.
	maximum, err := runtime.LifetimeMaximum(t.Context())
	// Then.
	require.NoError(t, err)
	require.Zero(t, maximum)
	cached, ok := runtime.Limits.Get("org")
	require.True(t, ok)
	require.Zero(t, cached)
}
