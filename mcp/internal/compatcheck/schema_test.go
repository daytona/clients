// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompareSchemasChecksExistingInputsRecursively(t *testing.T) {
	tests := []struct {
		name, base, current string
		breaking            bool
	}{
		{
			"optional addition", `{"type":"object","additionalProperties":false,"properties":{"old":{"type":"string"}}}`,
			`{"type":"object","additionalProperties":false,"properties":{"old":{"type":"string"},"new":{"type":"boolean"}}}`, false,
		},
		{
			"typed addition to an open object", `{"type":"object","properties":{"old":{"type":"string"}}}`,
			`{"type":"object","properties":{"old":{"type":"string"},"new":{"type":"boolean"}}}`, true,
		},
		{
			"untyped addition to an open object", `{"type":"object","additionalProperties":true}`,
			`{"type":"object","additionalProperties":true,"properties":{"new":{"description":"anything"}}}`, false,
		},
		{
			"addition under a refusing pattern", `{"patternProperties":{"^x-":false,"^x-a":{"type":"string"}},"additionalProperties":false}`,
			`{"patternProperties":{"^x-":false,"^x-a":{"type":"string"}},"additionalProperties":false,"properties":{"x-ab":{"type":"integer"}}}`, false,
		},
		{
			"required addition", `{"type":"object","properties":{"old":{"type":"string"}}}`,
			`{"type":"object","required":["new"],"properties":{"old":{"type":"string"},"new":{"type":"boolean"}}}`, true,
		},
		{
			"required removed", `{"type":"object","required":["old"],"properties":{"old":{"type":"string"}}}`,
			`{"type":"object","properties":{"old":{"type":"string"}}}`, false,
		},
		{"required reordered", `{"required":["a","b"]}`, `{"required":["b","a"]}`, false},
		{
			"input renamed", `{"properties":{"old":{"type":"string"}}}`,
			`{"properties":{"new":{"type":"string"}}}`, true,
		},
		{"type changed", `{"type":"string"}`, `{"type":"integer"}`, true},
		{"default changed", `{"default":20}`, `{"default":10}`, true},
		{"bound added", `{"type":"integer"}`, `{"type":"integer","maximum":100}`, true},
		{"bound tightened", `{"maximum":100}`, `{"maximum":50}`, true},
		{"bound widened", `{"maximum":100}`, `{"maximum":200}`, true},
		{"pattern dropped", `{"type":"string","pattern":"^a"}`, `{"type":"string"}`, false},
		{"pattern changed", `{"pattern":"^a"}`, `{"pattern":"^b"}`, true},
		{"string pattern added", `{"type":"string"}`, `{"type":"string","pattern":"^a"}`, true},
		{"negated pattern dropped", `{"not":{"pattern":"^a"}}`, `{"not":{}}`, true},
		{"enum changed", `{"enum":["a","b"]}`, `{"enum":["a"]}`, true},
		{"enum reordered", `{"enum":["all","running"]}`, `{"enum":["running","all"]}`, false},
		{"oneOf alternative relaxed", `{"oneOf":[{"required":["a"]},{"required":["b"]}]}`, `{"oneOf":[{},{"required":["b"]}]}`, true},
		{"oneOf alternative tightened", `{"oneOf":[{},{"required":["b"]}]}`, `{"oneOf":[{"required":["a"]},{"required":["b"]}]}`, true},
		{"anyOf alternative relaxed", `{"anyOf":[{"required":["a"]},{"required":["b"]}]}`, `{"anyOf":[{},{"required":["b"]}]}`, false},
		{"negated required relaxed", `{"not":{"required":["a","b"]}}`, `{"not":{"required":["a"]}}`, true},
		{"negated required tightened", `{"not":{"required":["a"]}}`, `{"not":{"required":["a","b"]}}`, true},
		{"negated description", `{"not":{"enum":["."],"description":"old"}}`, `{"not":{"enum":["."],"description":"new"}}`, false},
		{"condition relaxed", `{"if":{"required":["a","b"]},"then":{"required":["c"]}}`, `{"if":{"required":["a"]},"then":{"required":["c"]}}`, true},
		{"enum member replaced", `{"enum":["a","b"]}`, `{"enum":["a","c"]}`, true},
		{
			"open map property narrows", `{"properties":{"env":{"additionalProperties":{"type":"string"}}}}`,
			`{"properties":{"env":{"additionalProperties":{"type":"string"},"properties":{"HOME":{"type":"string","minLength":1}}}}}`, true,
		},
		{
			"open map property keeps the value schema", `{"properties":{"env":{"additionalProperties":{"type":"string"}}}}`,
			`{"properties":{"env":{"additionalProperties":{"type":"string"},"properties":{"HOME":{"type":"string"}}}}}`, false,
		},
		{
			"pattern property narrows", `{"patternProperties":{"^x-":{"type":"string"}}}`,
			`{"patternProperties":{"^x-":{"type":"string"}},"properties":{"x-a":{"type":"string","maxLength":3}}}`, true,
		},
		{
			"closed object property", `{"additionalProperties":false,"properties":{"a":{"type":"string"}}}`,
			`{"additionalProperties":false,"properties":{"a":{"type":"string"},"b":{"type":"string","minLength":1}}}`, false,
		},
		{"schema type changed", `false`, `{"type":"string"}`, true},
		{"schema to boolean", `{"type":"string"}`, `false`, true},
		{"same boolean", `false`, `false`, false},
		{
			"nested removed", `{"properties":{"parent":{"properties":{"child":{"type":"string"}}}}}`,
			`{"properties":{"parent":{"properties":{}}}}`, true,
		},
		{
			"description property removed", `{"properties":{"description":{"type":"string"}}}`,
			`{"properties":{}}`, true,
		},
		{
			"map value description", `{"additionalProperties":{"type":"string","description":"old"}}`,
			`{"additionalProperties":{"description":"new","type":"string"}}`, false,
		},
		{
			"map value type", `{"additionalProperties":{"type":"string"}}`,
			`{"additionalProperties":{"type":"number"}}`, true,
		},
		{
			"array description", `{"items":{"description":"old","type":"string"}}`,
			`{"items":{"description":"new","type":"string"}}`, false,
		},
		{"array type", `{"items":{"type":"string"}}`, `{"items":{"type":"number"}}`, true},
		{
			"alternative description", `{"anyOf":[{"type":"string","description":"old"}]}`,
			`{"anyOf":[{"type":"string","description":"new"}]}`, false,
		},
		{"alternative changed", `{"anyOf":[{"type":"string"}]}`, `{"anyOf":[{"type":"number"}]}`, true},
		{"alternative added", `{"anyOf":[{"type":"string"}]}`, `{"anyOf":[{"type":"string"},{"type":"number"}]}`, true},
		{"alternatives reordered", `{"oneOf":[{"type":"string"},{"type":"null"}]}`, `{"oneOf":[{"type":"null"},{"type":"string"}]}`, false},
		{"reordered and changed", `{"anyOf":[{"type":"string"},{"type":"null"}]}`, `{"anyOf":[{"type":"null"},{"type":"number"}]}`, true},
		{"tuple reordered", `{"prefixItems":[{"type":"string"},{"type":"null"}]}`, `{"prefixItems":[{"type":"null"},{"type":"string"}]}`, true},
		{"pattern added", `{"patternProperties":{}}`, `{"patternProperties":{"x":{"type":"string"}}}`, true},
		{"large integer", `{"maximum":9007199254740992}`, `{"maximum":9007199254740993}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given / When
			changes, err := compareSchemas(json.RawMessage(tt.base), json.RawMessage(tt.current), "input")
			// Then
			require.NoError(t, err)
			require.Equal(t, tt.breaking, len(changes) > 0, "%v", changes)
		})
	}
}

func TestCompareSchemasRejectsMalformedKeywords(t *testing.T) {
	for _, schema := range []string{
		`{"properties":[]}`, `{"required":1}`, `{"anyOf":"invalid"}`,
	} {
		t.Run(schema, func(t *testing.T) {
			// Given / When
			_, err := compareSchemas(json.RawMessage(`{}`), json.RawMessage(schema), "input")
			// Then
			require.ErrorIs(t, err, errInvalidContract)
		})
	}
}

func TestCompareSchemasWordsAChangeFoundInReverseNeutrally(t *testing.T) {
	// Given: a negated requirement that was relaxed, which only the reverse
	// pass finds.
	base := json.RawMessage(`{"not":{"required":["a","b"]}}`)
	current := json.RawMessage(`{"not":{"required":["a"]}}`)
	// When
	changes, err := compareSchemas(base, current, "$")
	// Then: the place is named, without the backwards "became required".
	require.NoError(t, err)
	require.Equal(t, []string{"$.not.required.b: constraint changed"}, changes)
}
