// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestFileDistinguishesEmptyFromMissing(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.PutFile("/workspace/empty", nil)
	// When
	data := d.File("/workspace/empty")
	// Then
	require.NotNil(t, data)
	require.Empty(t, data)
	require.Nil(t, d.File("/workspace/missing"))
}
