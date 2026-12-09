// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMCPStdioLeavesCallerFilesOpen(t *testing.T) {
	// Given: the embedder owns both standard streams.
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
	input, err := os.Create(filepath.Join(t.TempDir(), "input"))
	require.NoError(t, err)
	defer input.Close()
	output, err := os.Create(filepath.Join(t.TempDir(), "output"))
	require.NoError(t, err)
	defer output.Close()
	var stderr bytes.Buffer
	root := NewRoot(output, &stderr)
	root.SetIn(input)
	root.SetArgs([]string{"--api-key", "fixture", "mcp"})
	// When: EOF ends the MCP session.
	err = root.ExecuteContext(t.Context())
	// Then: both files remain usable by the caller.
	require.NoError(t, err)
	_, err = input.Seek(0, 0)
	require.NoError(t, err)
	_, err = output.WriteString("subsequent output")
	require.NoError(t, err)
}
