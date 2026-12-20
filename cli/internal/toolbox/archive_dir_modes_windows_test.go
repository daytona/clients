// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build windows

package toolbox

import (
	"archive/tar"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func requireReadOnly(t *testing.T, path string, want bool) {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	require.Equal(t, want, info.Mode().Perm()&0o200 == 0, "read-only attribute of %s", path)
}

// skipWithoutDirectoryReadOnly skips a test on a file system that does not
// keep the read-only attribute of a directory (Wine reports it as unset).
func skipWithoutDirectoryReadOnly(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o500))
	info, err := os.Stat(dir)
	require.NoError(t, os.Chmod(dir, 0o777))
	require.NoError(t, err)
	if info.Mode().Perm()&0o200 != 0 {
		t.Skip("this file system does not keep a directory's read-only attribute")
	}
}

func clearReadOnly(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(path string, _ os.DirEntry, _ error) error {
			_ = os.Chmod(path, 0o777)
			return nil
		})
	})
}

func TestExtractArchive_keepsAttributesOfExistingDirectories_onWindows(t *testing.T) {
	skipWithoutDirectoryReadOnly(t)
	// Given an existing sub\ with a local file.
	dst := t.TempDir()
	clearReadOnly(t, dst)
	require.NoError(t, os.Mkdir(filepath.Join(dst, "sub"), 0o777))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "sub", "local.txt"), []byte("local"), 0o666))
	stream := writeTar(t,
		&tar.Header{Name: "./sub/", Typeflag: tar.TypeDir, Mode: 0o500},
		&tar.Header{Name: "./sub/new.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
	)

	// When a stream with a read-only entry for it is extracted.
	require.NoError(t, ExtractArchive(stream, dst))

	// Then sub\ does not become read-only and keeps its file.
	requireReadOnly(t, filepath.Join(dst, "sub"), false)
	data, err := os.ReadFile(filepath.Join(dst, "sub", "local.txt"))
	require.NoError(t, err)
	require.Equal(t, "local", string(data))
}

func TestExtractArchive_appliesReadOnlyToCreatedDirectories_onWindows(t *testing.T) {
	skipWithoutDirectoryReadOnly(t)
	// Given a stream that creates a read-only directory with a file in it.
	dst := t.TempDir()
	clearReadOnly(t, dst)
	stream := writeTar(t,
		&tar.Header{Name: "./ro/", Typeflag: tar.TypeDir, Mode: 0o500},
		&tar.Header{Name: "./ro/file.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
		&tar.Header{Name: "./rw/", Typeflag: tar.TypeDir, Mode: 0o755},
	)

	// When it is extracted.
	require.NoError(t, ExtractArchive(stream, dst))

	// Then the created directories carry their recorded attribute.
	requireReadOnly(t, filepath.Join(dst, "ro"), true)
	requireReadOnly(t, filepath.Join(dst, "rw"), false)
	data, err := os.ReadFile(filepath.Join(dst, "ro", "file.txt"))
	require.NoError(t, err)
	require.Equal(t, "x", string(data))
}

func TestExtractArchive_leavesReplacedDirectory_onWindows(t *testing.T) {
	skipWithoutDirectoryReadOnly(t)
	// Given a created directory replaced by another one before the
	// extraction ends.
	dst := t.TempDir()
	clearReadOnly(t, dst)
	stream := writeTar(t,
		&tar.Header{Name: "made/", Typeflag: tar.TypeDir, Mode: 0o500},
		&tar.Header{Name: "after.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
	)
	archiveBeforeRegularOpen = func(target string) {
		if filepath.Base(target) != "after.txt" {
			return
		}
		require.NoError(t, os.Rename(filepath.Join(dst, "made"), filepath.Join(dst, "moved")))
		require.NoError(t, os.Mkdir(filepath.Join(dst, "made"), 0o777))
	}
	t.Cleanup(func() { archiveBeforeRegularOpen = nil })

	// When it is extracted, then the replacement is not made read-only and
	// the change is reported.
	err := ExtractArchive(stream, dst)
	require.ErrorContains(t, err, "changed while the archive was extracted")
	requireReadOnly(t, filepath.Join(dst, "made"), false)
}
