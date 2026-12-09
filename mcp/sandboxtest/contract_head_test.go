// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestContract_whenHeadUsesGetRouteReturnsHeadersWithoutBody(t *testing.T) {
	for _, target := range []string{"/info", "/files?path=/workspace", "/files/download?path=/workspace/a", "/processes"} {
		t.Run(target, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.PutFile("/workspace/a", []byte("content"))
			// When
			response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "HEAD", target, nil))
			// Then
			require.Equal(t, 200, response.status)
			require.NotEmpty(t, response.header.Get("Content-Type"))
			require.Empty(t, response.body)
		})
	}
}
