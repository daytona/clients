// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestSessionCommand_whenSettingsOverriddenRejectsRequest(t *testing.T) {
	for _, field := range []string{
		`"argv":["echo"]`, `"cwd":"/workspace"`, `"env":{"KEY":"value"}`,
		`"shell":"sh"`, `"login":true`, `"user":"guest"`, `"tag":"job"`, `"kind":"pty"`,
		`"cwd":""`, `"shell":""`, `"user":""`, `"tag":""`, `"argv":[]`,
	} {
		t.Run(field, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			body := `{"sessionId":"shell","shellCommand":"echo",` + field + `}`
			// When
			response := exchange(t, d, jsonRequest(t, "/processes", body))
			// Then
			require.Equal(t, 400, response.status)
		})
	}
}

func TestProcessCreate_whenEnvironmentInvalidRejectsRequest(t *testing.T) {
	for _, env := range []string{`{"":"v"}`, `{"A=B":"v"}`, `{"A\u0000":"v"}`, `{"A":"v\u0000"}`} {
		t.Run(env, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			body := `{"shellCommand":"echo","env":` + env + `}`
			// When
			response := exchange(t, d, jsonRequest(t, "/processes", body))
			// Then
			require.Equal(t, 400, response.status)
		})
	}
}
