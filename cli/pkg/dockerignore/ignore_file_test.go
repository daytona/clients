// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package dockerignore

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAnIgnoreFileThatCannotBeReadFailsTheLoad(t *testing.T) {
	for _, name := range []string{FileName, "Dockerfile.dockerignore"} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(filepath.Join(dir, "Dockerfile")); err == nil {
			t.Errorf("%s that is a directory loaded without an error", name)
		}
	}

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions are not enforced")
	}
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	writeFile(t, filepath.Join(locked, FileName), ".env\n")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if _, err := LoadOwn(locked); err == nil {
		t.Error("an ignore file whose status cannot be read loaded without an error")
	}
}

func TestAnEmptyIgnoreFileStillCounts(t *testing.T) {
	dir := t.TempDir()
	rules := loadRules(t, dir, "# nothing\n")
	source, _ := rules.Source(dir)
	if !rules.Empty() || !source.HasIgnoreFile() {
		t.Error("an ignore file without rules was not counted as present")
	}

	emptyDir := t.TempDir()
	missing, err := Load(filepath.Join(emptyDir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	source, inside := missing.Source(emptyDir)
	if !inside {
		t.Fatal("the context root was taken as outside its own context")
	}
	if source.HasIgnoreFile() {
		t.Error("a missing ignore file was counted as present")
	}
}

func TestOwnIgnoreFileAppliesOnTopOfTheContextRules(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "src", FileName), "*.pem\nbuild/\n!keep.pem\n")
	rules := loadRules(t, dir, "/.env\n")
	own, err := LoadOwn(filepath.Join(dir, "src"))
	if err != nil || own == nil {
		t.Fatalf("LoadOwn: %v, %v", own, err)
	}
	source, _ := rules.Source(filepath.Join(dir, "src"))
	source = source.WithOwn(own)

	for entry, excluded := range map[string]bool{
		"a.pem":         true,
		"deep/b.pem":    true, // earlier versions matched "*.pem" at any depth
		"build/out.o":   true,
		"keep.pem":      false, // a "!" rule of the same file keeps it
		"main.py":       false,
		"deep/main.py":  false,
		"deep/keep.pem": true,
	} {
		if got := source.Excludes(entry); got != excluded {
			t.Errorf("Excludes(%q) = %v, want %v", entry, got, excluded)
		}
	}
	if !rules.AppliesOwn(filepath.Join(dir, "src")) || !rules.AppliesOwn(dir) {
		t.Error("the own ignore file of a source was not applied")
	}

	writeFile(t, filepath.Join(dir, "Dockerfile.dockerignore"), ".env\n")
	replaced, err := Load(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if replaced.AppliesOwn(dir) {
		t.Error("the context .dockerignore applied next to Dockerfile.dockerignore")
	}
}

func TestRelativeSpellsNamesAsTheirDirectoryListsThem(t *testing.T) {
	dir := t.TempDir()
	if base := os.Getenv("CASE_INSENSITIVE_TEST_DIR"); base != "" {
		scratch, err := os.MkdirTemp(base, "rel-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(scratch) })
		writeFile(t, filepath.Join(scratch, "probe"), "")
		if _, err := os.Stat(filepath.Join(scratch, "PROBE")); err == nil {
			dir = scratch
		}
	}
	writeFile(t, filepath.Join(dir, "Secrets", "token.txt"), "token")
	rules := loadRules(t, dir, "Secrets\n")
	if _, err := os.Stat(filepath.Join(dir, "SECRETS", "TOKEN.TXT")); err != nil {
		// Case-sensitive: names are taken as written.
		if got, _ := rules.Relative(filepath.Join(dir, "Secrets", "token.txt")); got != "Secrets/token.txt" {
			t.Errorf("Relative = %q", got)
		}
		t.Skip("no case-insensitive directory available")
	}
	for _, written := range []string{"SECRETS/TOKEN.TXT", "secrets/Token.txt"} {
		got, inside := rules.Relative(filepath.Join(dir, filepath.FromSlash(written)))
		if !inside || got != "Secrets/token.txt" {
			t.Errorf("Relative(%q) = %q, %v", written, got, inside)
		}
	}
}
