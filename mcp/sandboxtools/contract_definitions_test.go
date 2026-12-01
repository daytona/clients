// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestContractDefinitionsHaveTypedValidSchemas(t *testing.T) {
	// Given / When
	tools := Definitions(false)
	// Then
	for _, tool := range tools {
		t.Run(tool.Name, func(t *testing.T) {
			input, ok := tool.InputSchema.(*jsonschema.Schema)
			require.True(t, ok, "input schema must be typed")
			_, err := input.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
			require.NoError(t, err)
			for name, property := range input.Properties {
				require.NotEmpty(t, property.Description, "input %s", name)
			}
			if tool.OutputSchema != nil {
				output, outputOK := tool.OutputSchema.(*jsonschema.Schema)
				require.True(t, outputOK, "output schema must be typed")
				_, outputErr := output.Resolve(nil)
				require.NoError(t, outputErr)
			}
		})
	}
}

func TestContractDefinitionsDeclareAnnotationsAndResultKinds(t *testing.T) {
	// Given
	tests := []struct {
		name                                    string
		readOnly, destructive, idempotent, open bool
		output                                  bool
	}{
		{"sandbox_exec", false, true, false, true, false},
		{"sandbox_process_list", true, false, true, false, true},
		{"sandbox_process_logs", true, false, true, false, false},
		{"sandbox_process_kill", false, true, true, false, true},
		{"sandbox_read_file", true, false, true, false, false},
		{"sandbox_write_file", false, true, true, false, true},
		{"sandbox_edit_file", false, true, false, false, true},
		{"sandbox_list_files", true, false, true, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// When
			tool := definition(tt.name)
			// Then
			require.NotNil(t, tool)
			annotation := tool.Annotations
			require.NotNil(t, annotation)
			require.Equal(t, tt.readOnly, annotation.ReadOnlyHint)
			require.Equal(t, &tt.destructive, annotation.DestructiveHint)
			require.Equal(t, tt.idempotent, annotation.IdempotentHint)
			require.Equal(t, &tt.open, annotation.OpenWorldHint)
			require.Equal(t, tt.output, tool.OutputSchema != nil)
			require.Equal(t, 80000, tool.Meta["anthropic/maxResultSizeChars"])
		})
	}
}

func TestContractSandboxInputIsRequiredAndAdditive(t *testing.T) {
	// Given
	base := Definitions(false)
	// When
	project := Definitions(true)
	// Then
	require.Len(t, project, len(base))
	for i, tool := range project {
		schema, ok := tool.InputSchema.(*jsonschema.Schema)
		require.True(t, ok)
		require.Equal(t, "sandbox", schema.Required[0])
		require.Equal(t, "sandbox", schema.PropertyOrder[0])
		require.Equal(t, "string", schema.Properties["sandbox"].Type)
		encoded, err := json.Marshal(schema)
		require.NoError(t, err)
		var wire struct {
			Properties json.RawMessage `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(encoded, &wire))
		require.Contains(t, string(wire.Properties[:min(len(wire.Properties), 20)]), `"sandbox"`)
		delete(schema.Properties, "sandbox")
		schema.Required = schema.Required[1:]
		schema.PropertyOrder = schema.PropertyOrder[1:]
		actual, err := json.Marshal(tool)
		require.NoError(t, err)
		expected, err := json.Marshal(base[i])
		require.NoError(t, err)
		require.JSONEq(t, string(expected), string(actual))
	}
}

func TestContractDefinitionsAreIndependent(t *testing.T) {
	// Given
	first := Definitions(true)
	expected, err := json.Marshal(first)
	require.NoError(t, err)
	first[0].Annotations.ReadOnlyHint = true
	first[0].Meta["anthropic/maxResultSizeChars"] = 1
	schema, ok := first[0].InputSchema.(*jsonschema.Schema)
	require.True(t, ok)
	schema.Properties["env"].AdditionalProperties.Type = "integer"
	*schema.Properties["wait_seconds"].Maximum = 1
	schema.Required[0] = "changed"
	// When
	actual, err := json.Marshal(Definitions(true))
	// Then
	require.NoError(t, err)
	require.JSONEq(t, string(expected), string(actual))
}

func TestContractGrantsPartitionTools(t *testing.T) {
	// Given
	exec := []string{"sandbox_exec", "sandbox_process_list", "sandbox_process_logs", "sandbox_process_kill"}
	files := []string{"sandbox_read_file", "sandbox_write_file", "sandbox_edit_file", "sandbox_list_files"}
	for _, tool := range Definitions(false) {
		// When
		grant := ToolNeeds(tool.Name)
		// Then
		require.Equal(t, Grant{Exec: slices.Contains(exec, tool.Name), FS: slices.Contains(files, tool.Name)}, grant)
		require.NotEqual(t, Grant{}, grant)
	}
	require.Equal(t, Grant{}, ToolNeeds("unknown"))
}

func definition(name string) *mcp.Tool {
	for _, tool := range Definitions(false) {
		if tool.Name == name {
			return tool
		}
	}
	return nil
}
