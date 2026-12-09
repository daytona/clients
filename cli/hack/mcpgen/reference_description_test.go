// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSchemaReference_whenSiblingDescriptionOverridesTarget(t *testing.T) {
	for _, response := range []bool{false, true} {
		name := "request"
		if response {
			name = "response"
		}
		t.Run(name, func(t *testing.T) {
			// Given: two references to one target, only one with contextual guidance.
			contextual := strings.Repeat("界", 200)
			g := generator{doc: document{Components: components{Schemas: map[string]*wireSchema{
				"Target": {Type: json.RawMessage(`"string"`), Description: "target description"},
			}}}, unreviewed: map[string]bool{}}
			walker := g.walker(response)
			raw := &wireSchema{Type: json.RawMessage(`"object"`), Properties: map[string]*wireSchema{
				"context": {Ref: "#/components/schemas/Target", Description: contextual},
				"default": {Ref: "#/components/schemas/Target"},
			}}
			// When
			schema := walker.walk(raw, schemaPosition{name: "Fixture"})
			// Then: contextual text wins without mutating the shared target.
			want := contextual
			if !response {
				want = strings.Repeat("界", 160)
			}
			require.Equal(t, want, schema.Properties["context"].Description)
			require.Equal(t, "target description", schema.Properties["default"].Description)
		})
	}
}
