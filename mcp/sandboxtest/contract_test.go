// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEmbeddedContractMatchesPublishedToolbox(t *testing.T) {
	// Given: the embedded subset always loads, including in a published module.
	embedded := loadContract(t, embeddedContract)
	file, err := os.Open("../../contract/toolbox-openapi.json")
	if errors.Is(err, os.ErrNotExist) {
		t.Log("standalone module: embedded contract validated; repository contract unavailable")
		return
	}
	require.NoError(t, err)
	defer func() { require.NoError(t, file.Close()) }()
	data, err := io.ReadAll(io.LimitReader(file, 8<<20))
	require.NoError(t, err)
	var full struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(data, &full))
	// When: compare every method, query parameter, body and response we support.
	for path, methods := range embedded.Paths {
		for method, op := range methods {
			raw, found := full.Paths[path][method]
			require.True(t, found, "%s %s missing from contract", method, path)
			var original operation
			require.NoError(t, json.Unmarshal(raw, &original))
			want, encodeErr := json.Marshal(original)
			require.NoError(t, encodeErr)
			got, encodeErr := json.Marshal(op)
			require.NoError(t, encodeErr)
			// Then: annotations may change, executable schema fields may not.
			require.Equal(t, executableSchema(t, want), executableSchema(t, got), "%s %s", method, path)
		}
	}
	for name, schema := range embedded.Components.Schemas {
		require.Equal(t, executableSchema(t, full.Components.Schemas[name]), executableSchema(t, schema), name)
	}
}

func executableSchema(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	// Dynamic values are confined to the JSON Schema comparison boundary.
	var value any
	require.NoError(t, json.Unmarshal(raw, &value))
	stripAnnotations(value)
	return value
}

func stripAnnotations(value any) {
	switch node := value.(type) {
	case map[string]any:
		delete(node, "description")
		delete(node, "example")
		for _, child := range node {
			stripAnnotations(child)
		}
	case []any:
		for _, child := range node {
			stripAnnotations(child)
		}
	}
}

func TestResponseContractRejectsMalformedListing(t *testing.T) {
	// Given
	contract := loadContract(t, embeddedContract)
	rule := contract.responses["GET /files"][200]
	// When
	err := rule.media["application/json"].Validate([]map[string]string{{"name": "only-a-name"}})
	// Then
	require.Error(t, err)
}
