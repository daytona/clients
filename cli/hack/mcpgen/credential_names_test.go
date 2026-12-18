// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/credname"
	"github.com/stretchr/testify/require"
)

// The API tools' response filter redacts free-form map keys with the same
// list (cli/internal/mcp/apitools), so every name it lists is reviewed here.
func TestResponsePropertiesWithCredentialNamesNeedReview(t *testing.T) {
	names := append(append([]string{
		"authorization", "set_cookie", "session_id", "bearer", "jwt", "dsn",
		"connection_string", "connectionString", "tls_cert", "client_certificate", "otp",
	}, credname.Fragments()...), credname.Words()...)
	for _, name := range names {
		walker := schemaWalker{active: make(map[*wireSchema]bool), unreviewed: make(map[string]bool), response: true}
		wire := &wireSchema{Type: json.RawMessage(`"object"`), Properties: map[string]*wireSchema{
			name:    {Type: json.RawMessage(`"string"`)},
			"owner": {Type: json.RawMessage(`"string"`)},
		}}
		schema := walker.walk(wire, schemaPosition{name: "Fixture"})
		require.True(t, schema.Properties[name].Redact, name)
		require.True(t, walker.unreviewed["property Fixture."+name], name)
		require.False(t, schema.Properties["owner"].Redact)
		require.False(t, walker.unreviewed["property Fixture.owner"])
	}
}
