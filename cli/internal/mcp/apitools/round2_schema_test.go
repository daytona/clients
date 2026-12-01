// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
)

func TestIntegerPathParametersRespectDeclaredInt32Range(t *testing.T) {
	for _, test := range []struct{ input, path string }{
		{`1234`, "/ports/1234"}, {`1e3`, "/ports/1000"}, {`2.0`, "/ports/2"},
		{`2147483647`, "/ports/2147483647"}, {`-2147483648`, "/ports/-2147483648"},
		{`"abc"`, ""}, {`"80"`, ""}, {`true`, ""}, {`1.5`, ""}, {`2147483648`, ""}, {`-2147483649`, ""},
	} {
		t.Run(test.input, func(t *testing.T) {
			// Given: a path port declared integer/int32 by the operation.
			op := apiindex.Operation{Path: "/ports/{port}", Parameters: []apiindex.Parameter{{
				Name: "port", In: "path", Required: true, Schema: &apiindex.Schema{Type: "integer", Format: "int32"},
			}}}
			// When.
			params, err := parseParameters(op, ReadInput{PathParams: map[string]json.RawMessage{"port": json.RawMessage(test.input)}})
			// Then.
			if test.path == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, test.path, params.path)
			}
		})
	}
}

func TestUnconstrainedArrayPreservesValuesWhileRedactingCredentials(t *testing.T) {
	// Given: OpenAPI permits any items when an array has no items schema.
	schema := &apiindex.Schema{Type: "array"}
	// When.
	output := filteredFixture(t, `["x",1,true,null,{"safe":"value","password":"private","nested":[{"token":"private","safe":2}]}]`, schema)
	// Then: retain safe values at every depth without exposing credentials.
	require.JSONEq(t, `["x",1,true,null,{"safe":"value","password":"[redacted]","nested":[{"token":"[redacted]","safe":2}]}]`, string(output.Body))
}
