// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"testing"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/cli/internal/mcp/credname"
	"github.com/stretchr/testify/require"
)

// The index generator classifies declared properties with the same list
// (hack/mcpgen), so a name added to it is redacted here and reviewed there.
func TestFilterRedactsEveryCredentialNameInOpenMaps(t *testing.T) {
	names := append(append([]string{
		"Authorization", "set_cookie", "session_id", "bearer_value", "id_jwt", "database_dsn",
		"connection_string", "connectionString", "tlsCert", "client_certificate", "otp_code",
	}, credname.Fragments()...), credname.Words()...)
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"labels": {Type: "object", Open: true},
	}}
	for _, name := range names {
		input, err := json.Marshal(map[string]any{"labels": map[string]string{name: "hidden", "owner": "ok"}})
		require.NoError(t, err)
		out := filteredFixture(t, string(input), schema)
		want, err := json.Marshal(map[string]any{"labels": map[string]string{name: "[redacted]", "owner": "ok"}})
		require.NoError(t, err)
		require.JSONEq(t, string(want), string(out.Body), name)
	}
}

func TestFilterKeepsLabelsThatOnlyContainAShortWord(t *testing.T) {
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"labels": {Type: "object", Open: true},
	}}
	out := filteredFixture(t, `{"labels":{"rootPath":"/srv","concert":"yes"}}`, schema)
	require.JSONEq(t, `{"labels":{"rootPath":"/srv","concert":"yes"}}`, string(out.Body))
}
