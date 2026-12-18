// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompareContractsChecksOutputsRecursively(t *testing.T) {
	tests := []struct {
		name, base, current string
		breaking            bool
	}{
		{"removed schema", `{"type":"object"}`, "", true},
		{"added schema", "", `{"type":"object"}`, false},
		{"absent schemas", "", "", false},
		{
			"removed field", `{"type":"object","properties":{"old":{"type":"string"}}}`,
			`{"type":"object","properties":{}}`, true,
		},
		{
			"renamed field", `{"type":"object","properties":{"old":{"type":"string"}}}`,
			`{"type":"object","properties":{"new":{"type":"string"}}}`, true,
		},
		{
			"changed type", `{"type":"object","properties":{"old":{"type":"string"}}}`,
			`{"type":"object","properties":{"old":{"type":"number"}}}`, true,
		},
		{
			"pattern dropped", `{"type":"object","properties":{"old":{"type":"string","pattern":"^a"}}}`,
			`{"type":"object","properties":{"old":{"type":"string"}}}`, true,
		},
		{
			"optional field added", `{"type":"object","properties":{"old":{"type":"string"}}}`,
			`{"type":"object","properties":{"old":{"type":"string"},"new":{"type":"boolean"}}}`, false,
		},
		{
			"required field added", `{"type":"object","properties":{"old":{"type":"string"}}}`,
			`{"type":"object","required":["new"],"properties":{"old":{"type":"string"},"new":{"type":"boolean"}}}`, false,
		},
		{
			"required became optional", `{"type":"object","required":["old"],"properties":{"old":{"type":"string"}}}`,
			`{"type":"object","properties":{"old":{"type":"string"}}}`, true,
		},
		{
			"optional became required", `{"type":"object","properties":{"old":{"type":"string"}}}`,
			`{"type":"object","required":["old"],"properties":{"old":{"type":"string"}}}`, false,
		},
		{
			"required reordered", `{"type":"object","required":["a","b"]}`,
			`{"type":"object","required":["b","a"]}`, false,
		},
		{
			"nested field removed", `{"type":"object","properties":{"parent":{"type":"object","properties":{"old":{"type":"string"}}}}}`,
			`{"type":"object","properties":{"parent":{"type":"object","properties":{}}}}`, true,
		},
		{
			"array required became optional", `{"type":"object","properties":{"rows":{"type":"array","items":{"type":"object","required":["id"]}}}}`,
			`{"type":"object","properties":{"rows":{"type":"array","items":{"type":"object"}}}}`, true,
		},
		{
			"array required field added", `{"type":"object","properties":{"rows":{"type":"array","items":{"type":"object"}}}}`,
			`{"type":"object","properties":{"rows":{"type":"array","items":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}}}}`, false,
		},
		{
			"map value type changed", `{"type":"object","additionalProperties":{"type":"string"}}`,
			`{"type":"object","additionalProperties":{"type":"number"}}`, true,
		},
		{
			"bound changed", `{"type":"object","properties":{"count":{"type":"integer","minimum":1}}}`,
			`{"type":"object","properties":{"count":{"type":"integer","minimum":0}}}`, true,
		},
		{
			"description changed", `{"type":"object","description":"before","properties":{"description":{"type":"string","description":"before"}}}`,
			`{"type":"object","description":"after","properties":{"description":{"type":"string","description":"after"}}}`, false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			read := func(schema string) contract {
				t.Helper()
				output := ""
				if schema != "" {
					output = `, "outputSchema": ` + schema
				}
				document := `{"tools":[{"name":"example","inputSchema":{"type":"object"}` +
					output + `}],"error_codes":[],"jsonrpc_errors":[]}`
				value, err := readContract(strings.NewReader(document))
				require.NoError(t, err)
				return value
			}
			base, current := read(tt.base), read(tt.current)
			// When
			changes, err := compareContracts(base, current)
			// Then
			require.NoError(t, err)
			require.Equal(t, tt.breaking, len(changes) > 0, "%v", changes)
			for _, change := range changes {
				require.Contains(t, change, "example.output")
				require.NotContains(t, change, "input")
			}
		})
	}
}

func TestReadContractRejectsMalformedOutputSchemas(t *testing.T) {
	for _, schema := range []string{
		`null`, `false`, `{"type":"string"}`, `{"type":"object","required":1}`,
		`{"type":"object","properties":{"count":{"type":"integer","minimum":"one"}}}`,
	} {
		t.Run(schema, func(t *testing.T) {
			// Given
			document := strings.Replace(contractFixture,
				`{"type": "object", "properties": {"path": {"type": "string"}}}`, schema, 1)
			// When
			_, err := readContract(strings.NewReader(document))
			// Then
			require.ErrorIs(t, err, errInvalidContract)
		})
	}
}
