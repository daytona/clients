// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build windows

package dockerignore

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A directory junction needs no privilege to create, and npm creates workspace links as junctions
// on Windows.
func TestRelativeResolvesADirectoryJunction(t *testing.T) {
	contextDir := t.TempDir()
	writeFile(t, filepath.Join(contextDir, "packages", "app", ".env"), "env")
	if err := os.Mkdir(filepath.Join(contextDir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(contextDir, "node_modules", "app")
	output, err := exec.Command("cmd", "/c", "mklink", "/J", junction, filepath.Join(contextDir, "packages", "app")).CombinedOutput()
	if err != nil {
		t.Skipf("cannot create a junction: %v: %s", err, output)
	}
	rules := loadRules(t, contextDir, "packages/app/.env\n")

	got, inside := rules.Relative(filepath.Join(junction, ".env"))
	if !inside || got != "packages/app/.env" {
		t.Errorf("Relative = %q, %v; want packages/app/.env", got, inside)
	}
	if source, _ := rules.Source(filepath.Join(junction, ".env")); !source.Excludes(".") {
		t.Error("a file reached through a junction was not excluded")
	}
}
