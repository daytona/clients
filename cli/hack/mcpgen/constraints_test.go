// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReferenceConstraintsSurviveProjection(t *testing.T) {
	// Given / When
	index, _ := fixtureIndex(t)
	props := operation(t, index, "create_gpu_sandbox").RequestBody.Properties
	// Then
	number := props["timeout_ms"]
	require.Equal(t, float64(1), *number.Minimum)
	require.Equal(t, float64(60000), *number.Maximum)
	require.JSONEq(t, "0", string(number.ExclusiveMinimum))
	require.JSONEq(t, "60001", string(number.ExclusiveMaximum))
	require.JSONEq(t, "0", string(number.Default))
	legacy := props["legacy"]
	require.Equal(t, float64(0), *legacy.Minimum)
	require.JSONEq(t, "true", string(legacy.ExclusiveMinimum))
	require.JSONEq(t, "false", string(legacy.ExclusiveMaximum))
	text := props["title"]
	require.Equal(t, 0, *text.MinLength)
	require.Equal(t, 64, *text.MaxLength)
	require.Equal(t, "^[a-z]+$", text.Pattern)
	require.JSONEq(t, `""`, string(text.Default))
	require.True(t, text.ReadOnly)
	require.Len(t, text.AllOf, 1)
	require.Equal(t, 32, *text.AllOf[0].MaxLength)
	array := props["values"]
	require.Equal(t, 0, *array.MinItems)
	require.Equal(t, 10, *array.MaxItems)
	require.True(t, array.UniqueItems)
	require.JSONEq(t, "[]", string(array.Default))
}

func TestConstraintsSurviveRequestDepthCutoff(t *testing.T) {
	// Given / When
	index, _ := fixtureIndex(t)
	root := operation(t, index, "create_gpu_sandbox").RequestBody
	leaf := root.Properties["level1"].Properties["level2"].Properties["level3"].Properties["level4"]
	// Then
	require.Empty(t, leaf.Properties)
	require.Equal(t, 0, *leaf.MinProperties)
	require.Equal(t, 3, *leaf.MaxProperties)
	require.JSONEq(t, `{"level5":"example"}`, string(leaf.Default))
	require.True(t, leaf.ReadOnly)
}

func TestEnumOpennessAndNullDefaultsSurviveReferences(t *testing.T) {
	// Given / When
	index, _ := fixtureIndex(t)
	props := operation(t, index, "create_gpu_sandbox").RequestBody.Properties
	// Then
	require.True(t, props["mode"].OpenEnum)
	require.Equal(t, []json.RawMessage{json.RawMessage(`"known"`)}, props["mode"].Enum)
	require.Equal(t, json.RawMessage("null"), props["mode"].Default)
	require.False(t, props["closed_mode"].OpenEnum)
	require.Equal(t, []json.RawMessage{json.RawMessage(`"a"`), json.RawMessage(`"b"`)}, props["closed_mode"].Enum)
}
