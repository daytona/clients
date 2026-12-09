// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestProcessCreationRequiresSafeAlias(t *testing.T) {
	for _, test := range []struct {
		name   string
		alias  string
		status int
	}{
		{"omitted", "", 201},
		{"safe", "build.Job_1-2", 201},
		{"maximum", strings.Repeat("a", 128), 201},
		{"too long", strings.Repeat("a", 129), 400},
		{"space", "build job", 400},
		{"slash", "build/job", 400},
		{"unicode", "café", 400},
		{"dot", ".", 400},
		{"parent segment", "..", 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			body, err := json.Marshal(struct {
				ShellCommand string `json:"shellCommand"`
				Name         string `json:"name,omitempty"`
			}{ShellCommand: "x", Name: test.alias})
			require.NoError(t, err)
			// When
			response := exchange(t, d, jsonRequest(t, "/processes", string(body)))
			// Then
			require.Equal(t, test.status, response.status)
		})
	}
}
