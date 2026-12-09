// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestBody_whenRequiredInlineOrReferenced(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"inline required", `{"required":true,"content":{"application/json":{"schema":{"type":"object"}}}}`, true},
		{"referenced required", `{"$ref":"#/components/requestBodies/Required"}`, true},
		{"optional", `{"content":{"application/json":{"schema":{"type":"object"}}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			var doc document
			require.NoError(t, json.Unmarshal([]byte(`{
				"security":[{"api_key":[]}],
				"paths":{"/fixture":{"post":{"operationId":"update_fixture","requestBody":`+tc.body+`}}},
				"components":{"requestBodies":{"Required":{"required":true,"content":{"application/json":{"schema":{"type":"object"}}}}}}
			}`), &doc))
			g := generator{doc: doc, review: classification{Writes: map[string]string{"update_fixture": "write"}},
				unreviewed: map[string]bool{}}
			// When
			index := g.index()
			// Then: the serialized metadata retains the contract's required flag.
			encoded, err := json.Marshal(operation(t, index, "update_fixture"))
			require.NoError(t, err)
			var metadata struct {
				Required bool `json:"request_body_required"`
			}
			require.NoError(t, json.Unmarshal(encoded, &metadata))
			require.Equal(t, tc.want, metadata.Required)
		})
	}
}
