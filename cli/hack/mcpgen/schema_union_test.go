// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSchemaProjectionPreservesMultipleNonNullTypes(t *testing.T) {
	// Given: a valid OpenAPI 3.1 union rather than just a nullable single type.
	walker := schemaWalker{active: make(map[*wireSchema]bool), unreviewed: make(map[string]bool)}
	wire := &wireSchema{Type: json.RawMessage(`["string","integer","null"]`)}
	// When.
	schema := walker.walk(wire, schemaPosition{})
	// Then: neither allowed non-null alternative is silently discarded.
	require.Empty(t, schema.Type)
	require.True(t, schema.Nullable)
	require.Len(t, schema.AllOf, 1)
	require.Len(t, schema.AllOf[0].AnyOf, 3)
	require.Equal(t, "string", schema.AllOf[0].AnyOf[0].Type)
	require.Equal(t, "integer", schema.AllOf[0].AnyOf[1].Type)
	require.Equal(t, "null", schema.AllOf[0].AnyOf[2].Type)
}
