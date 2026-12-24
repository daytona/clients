// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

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
	contextDir := filepath.Join(caseInsensitiveDir(t), "ctx")
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), "secrets/\n")
	writeTestFile(t, filepath.Join(contextDir, "secrets", "token.txt"), excludedMarker+" token")
	identityOf = func(string, bool) (fileIdentity, bool) { return unixFileIdentity(0, 0) }
	t.Cleanup(func() { identityOf = readFileIdentity })

	for _, strict := range []bool{false, true} {
		for _, source := range []string{"SECRETS", "SECRETS/token.txt", "Secrets/Token.txt"} {
			if names := buildLinkedSource(t, contextDir, source, strict).names; len(names) != 0 {
				t.Errorf("source %s, strict %v: archived %v", source, strict, names)
			}
		}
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
