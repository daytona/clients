// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const contractFixture = `{
	"tools": [{
		"name": "sandbox_example",
		"description": "Original description.",
		"inputSchema": {
			"type": "object", "required": ["path"], "additionalProperties": false,
			"properties": {
				"path": {"type": "string", "description": "Original path."},
				"limit": {"type": "integer", "default": 20, "minimum": 1, "maximum": 100}
			}
		},
		"annotations": {"readOnlyHint": true, "idempotentHint": true},
		"outputSchema": {"type": "object", "properties": {"path": {"type": "string"}}}
	}],
	"error_codes": [{"code": "BAD_REQUEST", "description": "Bad input."}],
	"jsonrpc_errors": [{"code": -32001, "description": "Configuration."}]
}`

func fixtureContract(t *testing.T) contract {
	t.Helper()
	value, err := readContract(strings.NewReader(contractFixture))
	require.NoError(t, err)
	return value
}

func TestCompareContractsRejectsBreakingChanges(t *testing.T) {
	tests := []struct {
		name   string
		change func(*contract)
		want   string
	}{
		{"remove tool", func(c *contract) { c.Tools = nil }, "tool removed"},
		{"rename tool", func(c *contract) { c.Tools[0].Name = "renamed" }, "tool removed"},
		{"remove input", func(c *contract) {
			c.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
		}, "path: input removed"},
		{"change annotation", func(c *contract) {
			c.Tools[0].Annotations = json.RawMessage(`{"readOnlyHint":false,"idempotentHint":true}`)
		}, "annotations changed"},
		{"add annotation", func(c *contract) {
			c.Tools[0].Annotations = json.RawMessage(`{"readOnlyHint":true,"idempotentHint":true,"openWorldHint":false}`)
		}, "annotations changed"},
		{"remove annotations", func(c *contract) { c.Tools[0].Annotations = nil }, "annotations changed"},
		{"remove error", func(c *contract) { c.ErrorCodes = nil }, "BAD_REQUEST"},
		{"rename error", func(c *contract) { c.ErrorCodes[0].Code = "RENAMED" }, "BAD_REQUEST"},
		{"remove rpc error", func(c *contract) { c.JSONRPCErrors = nil }, "-32001"},
		{"renumber rpc error", func(c *contract) { c.JSONRPCErrors[0].Code = -32002 }, "-32001"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			base, current := fixtureContract(t), fixtureContract(t)
			tt.change(&current)
			// When
			changes, err := compareContracts(base, current)
			// Then
			require.NoError(t, err)
			require.Contains(t, strings.Join(changes, "\n"), tt.want)
		})
	}
}

func TestCompareContractsAllowsOnlyCautiousAnnotationChanges(t *testing.T) {
	const hints = `{"readOnlyHint":false,"destructiveHint":false,"idempotentHint":true,"openWorldHint":false}`
	tests := []struct {
		name, before, after string
		compatible          bool
	}{
		{
			"destructive and open world turn true", hints,
			`{"readOnlyHint":false,"destructiveHint":true,"idempotentHint":true,"openWorldHint":true}`, true,
		},
		{
			"open world turns true", hints,
			`{"readOnlyHint":false,"destructiveHint":false,"idempotentHint":true,"openWorldHint":true}`, true,
		},
		{"destructive turns false", `{"destructiveHint":true}`, `{"destructiveHint":false}`, false},
		{"open world turns false", `{"openWorldHint":true}`, `{"openWorldHint":false}`, false},
		{
			"read-only turns true", hints,
			`{"readOnlyHint":true,"destructiveHint":false,"idempotentHint":true,"openWorldHint":false}`, false,
		},
		{
			"idempotent turns false", hints,
			`{"readOnlyHint":false,"destructiveHint":false,"idempotentHint":false,"openWorldHint":false}`, false,
		},
		{
			"open world turns true while read-only turns true", hints,
			`{"readOnlyHint":true,"destructiveHint":false,"idempotentHint":true,"openWorldHint":true}`, false,
		},
		{"open world dropped", hints, `{"readOnlyHint":false,"destructiveHint":false,"idempotentHint":true}`, false},
		{"unset open world turns true", `{"readOnlyHint":false}`, `{"readOnlyHint":false,"openWorldHint":true}`, false},
		{"null open world turns true", `{"openWorldHint":null}`, `{"openWorldHint":true}`, false},
		{"null annotations turn empty", `null`, `{}`, false},
		{"empty annotations turn null", `{}`, `null`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			base, current := fixtureContract(t), fixtureContract(t)
			base.Tools[0].Annotations = json.RawMessage(tt.before)
			current.Tools[0].Annotations = json.RawMessage(tt.after)
			// When
			changes, err := compareContracts(base, current)
			// Then
			require.NoError(t, err)
			if tt.compatible {
				require.Empty(t, changes)
			} else {
				require.Equal(t, []string{"sandbox_example: annotations changed"}, changes)
			}
		})
	}
}

func TestCompareContractsAllowsDescriptionsAndAdditions(t *testing.T) {
	// Given
	base := fixtureContract(t)
	updated := strings.ReplaceAll(contractFixture, "Original", "Reworded")
	updated = strings.Replace(updated, `"path": {"type": "string"}}}`, `"path": {"type": "string"}, "new_field": {"type": "boolean"}}}`, 1)
	current, err := readContract(strings.NewReader(updated))
	require.NoError(t, err)
	current.Tools = append(current.Tools, toolContract{
		Name: "sandbox_new_tool", InputSchema: json.RawMessage(`{"type":"object"}`),
	})
	current.ErrorCodes[0].Description = "Reworded error."
	current.ErrorCodes = append(current.ErrorCodes, codeDescription{Code: "NEW_CODE"})
	current.JSONRPCErrors[0].Description = "Reworded configuration."
	current.JSONRPCErrors = append(current.JSONRPCErrors, rpcDescription{Code: -32002})
	// When
	changes, err := compareContracts(base, current)
	// Then
	require.NoError(t, err)
	require.Empty(t, changes)
}

func TestReadContractRejectsMalformedDocuments(t *testing.T) {
	tests := []struct{ name, document string }{
		{"invalid JSON", "{"},
		{"missing lists", `{}`},
		{"null document", `null`},
		{"null lists", `{"tools":null,"error_codes":[],"jsonrpc_errors":[]}`},
		{"trailing data", contractFixture + "{}"},
		{"wrong code type", strings.Replace(contractFixture, `"BAD_REQUEST"`, `42`, 1)},
		{"non-object schema", strings.Replace(contractFixture, `"type": "object"`, `"type": "string"`, 1)},
		{"invalid schema", strings.Replace(contractFixture, `"minimum": 1`, `"minimum": "one"`, 1)},
		{"empty tool name", strings.Replace(contractFixture, `"sandbox_example"`, `""`, 1)},
		{"duplicate error code", strings.Replace(contractFixture, `"error_codes": [`, `"error_codes": [{"code":"BAD_REQUEST"},`, 1)},
		{"duplicate rpc code", strings.Replace(contractFixture, `"jsonrpc_errors": [`, `"jsonrpc_errors": [{"code":-32001},`, 1)},
		{"oversized file", strings.Repeat(" ", maxContractBytes+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given / When
			_, err := readContract(strings.NewReader(tt.document))
			// Then
			require.ErrorIs(t, err, errInvalidContract)
		})
	}
}
