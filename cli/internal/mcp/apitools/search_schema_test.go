// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"testing"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
)

func TestSearchSchema_whenConstraintsGuideAnOperation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value float64
		valid bool
	}{{"within bounds", 1.5, true}, {"below minimum", 0, false}, {"above maximum", 3, false}} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			schema := &apiindex.Schema{Type: "number", Minimum: new(float64(1)), Maximum: new(float64(2))}
			// When
			raw, err := renderSchema(schema)
			// Then: a standard JSON Schema consumer observes the same limits.
			require.NoError(t, err)
			var standard jsonschema.Schema
			require.NoError(t, json.Unmarshal(raw, &standard))
			resolved, err := standard.Resolve(nil)
			require.NoError(t, err)
			if tc.valid {
				require.NoError(t, resolved.Validate(tc.value))
			} else {
				require.Error(t, resolved.Validate(tc.value))
			}
		})
	}
}

func TestSearchSchema_whenCompositionIncludesNullableValues(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		valid bool
	}{
		{"declared variant", `"named"`, true},
		{"integer variant", "3", true},
		{"undeclared string", `"other"`, false},
		{"wrong type", "true", false},
		{"nullable variant", "null", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			schema := &apiindex.Schema{OneOf: []*apiindex.Schema{
				{Type: "string", Enum: []json.RawMessage{json.RawMessage(`"named"`)}},
				{Type: "integer", Nullable: true},
			}}
			var input any // JSON boundary: the validator consumes heterogeneous JSON.
			require.NoError(t, json.Unmarshal([]byte(tc.input), &input))
			// When
			raw, err := renderSchema(schema)
			// Then
			require.NoError(t, err)
			var standard jsonschema.Schema
			require.NoError(t, json.Unmarshal(raw, &standard))
			resolved, err := standard.Resolve(nil)
			require.NoError(t, err)
			if tc.valid {
				require.NoError(t, resolved.Validate(input))
			} else {
				require.Error(t, resolved.Validate(input))
			}
		})
	}
}

func TestSearchSchema_whenObjectControlsAdditionalProperties(t *testing.T) {
	for _, tc := range []struct {
		name   string
		schema *apiindex.Schema
		valid  bool
	}{
		{"closed object", &apiindex.Schema{Type: "object"}, false},
		{"closed properties", &apiindex.Schema{Properties: map[string]*apiindex.Schema{"name": {Type: "string"}}}, false},
		{"open object", &apiindex.Schema{Type: "object", Open: true}, true},
		{"typed map", &apiindex.Schema{Type: "object", AdditionalProperties: &apiindex.Schema{Type: "string"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given / When
			raw, err := renderSchema(tc.schema)
			// Then: standard validators must reject extra fields only on closed objects.
			require.NoError(t, err)
			var standard jsonschema.Schema
			require.NoError(t, json.Unmarshal(raw, &standard))
			resolved, err := standard.Resolve(nil)
			require.NoError(t, err)
			err = resolved.Validate(map[string]any{"extra": "value"})
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
