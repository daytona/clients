// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package daytona

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A directory junction needs no privilege to create, and npm creates workspace links as junctions
// on Windows.
func TestSourceThroughAJunctionIsMatchedByItsResolvedPath(t *testing.T) {
	contextDir := t.TempDir()
	writeTestFile(t, filepath.Join(contextDir, "packages", "app", ".env"), "env")
	require.NoError(t, os.Mkdir(filepath.Join(contextDir, "node_modules"), 0o755))
	junction := filepath.Join(contextDir, "node_modules", "app")
	output, err := exec.Command("cmd", "/c", "mklink", "/J", junction, filepath.Join(contextDir, "packages", "app")).CombinedOutput()
	if err != nil {
		t.Skipf("cannot create a junction: %v: %s", err, output)
	}
	ignore := loadTestDockerignore(t, contextDir, "packages/app/.env\n")

	relative, inside := ignore.relative(filepath.Join(junction, ".env"))
	assert.True(t, inside)
	assert.Equal(t, "packages/app/.env", relative)
	assert.Empty(t, archivePaths(t, ignore, filepath.Join(junction, ".env")))
}
