// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestProcessCommandShapeMatchesKind(t *testing.T) {
	for _, test := range []struct {
		name   string
		body   string
		status int
	}{
		{"code with argv", `{"kind":"code","argv":["x"],"language":"python"}`, 400},
		{"code with shell", `{"kind":"code","shellCommand":"x","language":"python"}`, 400},
		{"exec with code", `{"kind":"exec","code":"1"}`, 400},
		{"pty with code", `{"kind":"pty","code":"1"}`, 400},
		{"exec with language", `{"kind":"exec","shellCommand":"x","language":"python"}`, 400},
		{"session with command", `{"kind":"session","shellCommand":"x"}`, 400},
		{"exec shell", `{"kind":"exec","shellCommand":"x"}`, 201},
		{"exec argv", `{"kind":"exec","argv":["x"]}`, 201},
		{"code", `{"kind":"code","code":"1","language":"python"}`, 201},
		{"inferred code", `{"code":"1","language":"python"}`, 201},
		{"session", `{"kind":"session"}`, 201},
		{"session timeout", `{"kind":"session","timeoutMs":1}`, 400},
		{"session zero timeout", `{"kind":"session","timeoutMs":0}`, 400},
		{"interactive pty", `{"kind":"pty"}`, 201},
		{"pty argv", `{"kind":"pty","argv":["x"]}`, 201},
		{"exec terminal", `{"kind":"exec","argv":["x"],"terminal":{"cols":80,"rows":24}}`, 400},
		{"code terminal", `{"kind":"code","code":"1","language":"python","terminal":{"cols":80,"rows":24}}`, 400},
		{"session terminal", `{"kind":"session","terminal":{"cols":80,"rows":24}}`, 400},
		{"inferred exec terminal", `{"argv":["x"],"terminal":{"cols":80,"rows":24}}`, 400},
		{"pty terminal", `{"kind":"pty","terminal":{"cols":80,"rows":24}}`, 201},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			request := jsonRequest(t, "/processes", test.body)
			// When
			response := exchange(t, d, request)
			// Then
			require.Equal(t, test.status, response.status)
		})
	}
}
