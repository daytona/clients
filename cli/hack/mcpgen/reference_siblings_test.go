// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReferencePreservesSiblingEnumWhenTargetHasEnum(t *testing.T) {
	// Given.
	walker := schemaWalker{active: make(map[*wireSchema]bool), unreviewed: make(map[string]bool),
		components: components{Schemas: map[string]*wireSchema{
			"Mode": {Type: json.RawMessage(`"string"`), Enum: []json.RawMessage{json.RawMessage(`"a"`), json.RawMessage(`"b"`)}},
		}}}
	wire := &wireSchema{Ref: "#/components/schemas/Mode", Enum: []json.RawMessage{json.RawMessage(`"a"`)}}
	// When.
	schema := walker.walk(wire, schemaPosition{})
	// Then: both constraints survive, rather than the sibling replacing the target.
	require.Equal(t, walker.components.Schemas["Mode"].Enum, schema.Enum)
	require.Len(t, schema.AllOf, 1)
	require.Equal(t, wire.Enum, schema.AllOf[0].Enum)
}

func TestReferenceChainBecomesOpaqueWhenHopBudgetIsExceeded(t *testing.T) {
	for _, response := range []bool{false, true} {
		t.Run(fmt.Sprint(response), func(t *testing.T) {
			// Given: an acyclic chain, with no structural nesting.
			schemas := map[string]*wireSchema{"Ref129": {Type: json.RawMessage(`"string"`)}}
			for n := 128; n >= 0; n-- {
				schemas[fmt.Sprintf("Ref%d", n)] = &wireSchema{Ref: fmt.Sprintf("#/components/schemas/Ref%d", n+1)}
			}
			walker := schemaWalker{active: make(map[*wireSchema]bool), unreviewed: make(map[string]bool),
				components: components{Schemas: schemas}, response: response}
			// When.
			schema := walker.walk(schemas["Ref0"], schemaPosition{})
			// Then.
			require.Empty(t, schema.Type)
			require.Equal(t, response, schema.Redact)
		})
	}
}
