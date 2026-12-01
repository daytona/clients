// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/require"
)

// The helpers that rebuild an API object keep `<`, `>` and `&` literal, as
// the printer does, instead of json.Marshal's \u003c, \u003e and \u0026.
func TestRawOutputHelpers_doNotEscapeHTML(t *testing.T) {
	raw := json.RawMessage(`{"name":"R&D <ops>","value":"x"}`)

	added, err := withField(raw, "note", "a&b <c>")
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"R&D <ops>","value":"x","note":"a&b <c>"}`, string(added))
	require.Contains(t, string(added), `"R&D <ops>"`)
	require.Contains(t, string(added), `"a&b <c>"`)
	require.NotContains(t, string(added), "\n")

	cleaned := withoutWriteOnly(api.Raw[struct{}]{JSON: raw}, []string{"value"})
	require.Equal(t, `{"name":"R&D <ops>"}`, string(cleaned.JSON))
}
