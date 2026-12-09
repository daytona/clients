// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/stretchr/testify/require"
)

func TestScrubResponseKeepsMembersWhoseKeysCollideAfterRedaction(t *testing.T) {
	// Given: two object keys that differ only by the credentials they echo.
	ctx := creds.WithTokenRedaction(t.Context(), "dtn_first")
	creds.ObserveToken(ctx, "dtn_second")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://api.example.test/x", nil)
	require.NoError(t, err)
	node, err := parseResponseJSON([]byte(`{"key dtn_first":1,"key dtn_second":2,"plain":3}`))
	require.NoError(t, err)

	// When.
	scrubResponseNode(&http.Response{Request: request}, node)

	// Then: both members survive under distinct, deterministic keys.
	require.Len(t, node.object, 3)
	require.Equal(t, "1", string(node.object["key [redacted]"].scalar))
	require.Equal(t, "2", string(node.object["key [redacted] #2"].scalar))
	require.Equal(t, "3", string(node.object["plain"].scalar))
}
