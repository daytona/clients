// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package dockerignore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFileIdentityRules(t *testing.T) {
	allOnes := ^uint64(0)
	for _, tc := range []struct {
		name    string
		known   bool
		windows bool
		high    uint64
		low     uint64
	}{
		{"unix inode 0", false, false, 0, 0},
		{"unix inode", true, false, 0, 42},
		{"unix all ones is an inode", true, false, 0, allOnes},
		{"windows index 0", false, true, 0, 0},
		{"windows 64-bit all ones", false, true, 0, allOnes},
		{"windows 128-bit all ones", false, true, allOnes, allOnes},
		{"windows index", true, true, 0, 42},
		{"windows 128-bit id", true, true, 7, allOnes},
	} {
		var known bool
		if tc.windows {
			_, known = windowsFileIdentity(1, tc.high, tc.low)
		} else {
			_, known = unixFileIdentity(1, tc.low)
		}
		if known != tc.known {
			t.Errorf("%s: known %v, want %v", tc.name, known, tc.known)
		}
	}
}

func TestUnusableFileIdentitiesNeverMakeTwoDirectoriesTheSame(t *testing.T) {
	root := t.TempDir()
	contextDir := filepath.Join(root, "ctx")
	if err := os.MkdirAll(filepath.Join(contextDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, unusable := range map[string]func(string, bool) (fileIdentity, bool){
		"inode 0":          func(string, bool) (fileIdentity, bool) { return unixFileIdentity(0, 0) },
		"windows index 0":  func(string, bool) (fileIdentity, bool) { return windowsFileIdentity(0, 0, 0) },
		"windows all ones": func(string, bool) (fileIdentity, bool) { return windowsFileIdentity(0, 0, ^uint64(0)) },
	} {
		identityOf = unusable
		if _, within := relativeBySameFile(filepath.Join(root, "outside", "x"), contextDir); within {
			t.Errorf("%s: a directory outside the context was taken as the context", name)
		}
		// The paths themselves still decide.
		if relative, within := relativeBySameFile(filepath.Join(contextDir, "sub", "x"), contextDir); !within || relative != filepath.Join("sub", "x") {
			t.Errorf("%s: relative %q, %v", name, relative, within)
		}
	}
	identityOf = readFileIdentity
}

func TestOnDiskSpellingIsFoundWhenFileIdentitiesAreUnusable(t *testing.T) {
	dir := t.TempDir()
	if base := os.Getenv("CASE_INSENSITIVE_TEST_DIR"); base != "" {
		scratch, err := os.MkdirTemp(base, "id-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(scratch) })
		dir = scratch
	}
	writeFile(t, filepath.Join(dir, "Secrets", "token.txt"), "token")
	if _, err := os.Stat(filepath.Join(dir, "SECRETS", "TOKEN.TXT")); err != nil {
		t.Skip("no case-insensitive directory available")
	}
	rules := loadRules(t, dir, "Secrets\n")
	identityOf = func(string, bool) (fileIdentity, bool) { return unixFileIdentity(0, 0) }
	t.Cleanup(func() { identityOf = readFileIdentity })

	got, inside := rules.Relative(filepath.Join(dir, "SECRETS", "TOKEN.TXT"))
	if !inside || got != "Secrets/token.txt" {
		t.Errorf("Relative = %q, %v; want Secrets/token.txt", got, inside)
	}
	if source, _ := rules.Source(filepath.Join(dir, "SECRETS")); !source.Excludes(".") {
		t.Error("SECRETS was not excluded")
	}
}

func TestToExtendedLengthPath(t *testing.T) {
	for path, want := range map[string]string{
		`C:\a\b`:           `\\?\C:\a\b`,
		`\\server\share\x`: `\\?\UNC\server\share\x`,
		`\\?\C:\a`:         `\\?\C:\a`,
		`\\.\pipe\p`:       `\\.\pipe\p`,
		`relative\x`:       `relative\x`,
		`/unix/path`:       `/unix/path`,
	} {
		if got := toExtendedLengthPath(path); got != want {
			t.Errorf("toExtendedLengthPath(%q) = %q, want %q", path, got, want)
		}
	}
}
