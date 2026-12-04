// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestCodeLanguageUsesExplicitSession(t *testing.T) {
	for _, test := range []struct {
		name   string
		fields string
		status int
		code   string
	}{
		{name: "session language", fields: `,"sessionId":"kernel"`, status: 201},
		{name: "standalone missing language", status: 400, code: "BAD_REQUEST"},
		{name: "unknown language", fields: `,"language":"unknown"`, status: 400, code: "UNSUPPORTED_OPERATION"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			request := jsonRequest(t, "/processes", `{"kind":"code","code":"1"`+test.fields+`}`)
			// When
			response := exchange(t, d, request)
			// Then
			require.Equal(t, test.status, response.status)
			if test.code != "" {
				var envelope struct {
					Code string `json:"code"`
				}
				require.NoError(t, json.Unmarshal(response.body, &envelope))
				require.Equal(t, test.code, envelope.Code)
			}
		})
	}
}

func TestCodeRejectsUnsupportedProcessFields(t *testing.T) {
	for _, field := range []string{`"user":"guest"`, `"tag":"job"`, `"timeoutMs":1`, `"timeoutMs":0`} {
		t.Run(field, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			request := jsonRequest(t, "/processes", `{"kind":"code","code":"1","language":"python",`+field+`}`)
			// When
			response := exchange(t, d, request)
			// Then
			require.Equal(t, 400, response.status)
			var envelope struct {
				Code string `json:"code"`
			}
			require.NoError(t, json.Unmarshal(response.body, &envelope))
			require.Equal(t, "UNSUPPORTED_OPERATION", envelope.Code)
		})
	}
}
