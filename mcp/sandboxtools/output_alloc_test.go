// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutputWindow_whenRunesShareFrameAllocationsStayBounded(t *testing.T) {
	// Given
	data := bytes.Repeat([]byte("x"), 64<<10)
	// When
	allocations := testing.AllocsPerRun(2, func() {
		output, err := newProcessOutput("")
		require.NoError(t, err)
		require.NoError(t, output.decode(data, logStdout))
	})
	// Then
	require.Less(t, allocations, float64(100), "cursor storage must scale with spans, not runes")
}
