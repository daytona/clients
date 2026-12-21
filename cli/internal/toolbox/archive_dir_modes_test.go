// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package toolbox

import (
	"archive/tar"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func requirePerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	require.Equal(t, want, info.Mode().Perm(), "permission bits of %s", path)
}

// restoreModes makes the directories under root removable again once the
// test ends (a 0000 directory cannot be listed by its owner).
func restoreModes(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if entry != nil && entry.IsDir() {
				_ = os.Chmod(path, 0o755)
			}
			if err != nil && path != root {
				_ = os.Chmod(path, 0o755)
				return filepath.SkipDir
			}
			return nil
		})
		// A second pass reaches what the first could not list.
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, _ error) error {
			if entry != nil && entry.IsDir() {
				_ = os.Chmod(path, 0o755)
			}
			return nil
		})
	})
}

func TestExtractArchive_keepsModeOfExistingDirectories(t *testing.T) {
	// The sandbox's `tar -C dir -cf - .` names entries `./sub/`; other
	// writers name them `sub/`.
	for _, prefix := range []string{"./", ""} {
		for name, mode := range map[string]int64{"0777": 0o777, "0755": 0o755, "0000": 0o000, "0500": 0o500} {
			t.Run(prefix+"sub "+name, func(t *testing.T) {
				// Given a destination whose sub/ and sub/deep/ exist at 0700,
				// each with a file the archive does not name.
				dst := t.TempDir()
				restoreModes(t, dst)
				for _, dir := range []string{"sub", "sub/deep"} {
					path := filepath.Join(dst, filepath.FromSlash(dir))
					require.NoError(t, os.Mkdir(path, 0o700))
					require.NoError(t, os.Chmod(path, 0o700))
					require.NoError(t, os.WriteFile(filepath.Join(path, "local.txt"), []byte("local"), 0o600))
				}
				stream := writeTar(t,
					&tar.Header{Name: prefix, Typeflag: tar.TypeDir, Mode: mode},
					&tar.Header{Name: prefix + "sub/", Typeflag: tar.TypeDir, Mode: mode},
					&tar.Header{Name: prefix + "sub/deep/", Typeflag: tar.TypeDir, Mode: mode},
					&tar.Header{Name: prefix + "sub/deep/new.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
					&tar.Header{Name: prefix + "sub/new.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
				)

				// When a stream with entries for them is extracted.
				require.NoError(t, ExtractArchive(stream, dst))

				// Then the copy completes and both keep their mode and files.
				for _, dir := range []string{"sub", "sub/deep"} {
					path := filepath.Join(dst, filepath.FromSlash(dir))
					requirePerm(t, path, 0o700)
					data, err := os.ReadFile(filepath.Join(path, "local.txt"))
					require.NoError(t, err)
					require.Equal(t, "local", string(data))
					data, err = os.ReadFile(filepath.Join(path, "new.txt"))
					require.NoError(t, err)
					require.Equal(t, "x", string(data))
				}
			})
		}
	}
}

func TestExtractArchive_appliesRecordedModeToCreatedDirectories(t *testing.T) {
	// Given a destination where existing/ exists and the rest does not.
	dst := t.TempDir()
	restoreModes(t, dst)
	require.NoError(t, os.Mkdir(filepath.Join(dst, "existing"), 0o700))
	require.NoError(t, os.Chmod(filepath.Join(dst, "existing"), 0o700))
	stream := writeTar(t,
		// A new directory with ordinary bits.
		&tar.Header{Name: "new/", Typeflag: tar.TypeDir, Mode: 0o750},
		&tar.Header{Name: "new/file.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
		// A new directory inside an existing one.
		&tar.Header{Name: "existing/", Typeflag: tar.TypeDir, Mode: 0o777},
		&tar.Header{Name: "existing/made/", Typeflag: tar.TypeDir, Mode: 0o711},
		// New directories that would block their own children if their
		// bits applied before the children were written.
		&tar.Header{Name: "readonly/", Typeflag: tar.TypeDir, Mode: 0o500},
		&tar.Header{Name: "readonly/file.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
		&tar.Header{Name: "locked/", Typeflag: tar.TypeDir, Mode: 0o000},
		&tar.Header{Name: "locked/inner/", Typeflag: tar.TypeDir, Mode: 0o700},
		&tar.Header{Name: "locked/inner/file.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
		// A directory made for a child before its own entry arrives.
		&tar.Header{Name: "late/file.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
		&tar.Header{Name: "late/", Typeflag: tar.TypeDir, Mode: 0o701},
	)

	// When the stream is extracted.
	require.NoError(t, ExtractArchive(stream, dst))

	// Then every directory the copy created has its recorded bits, and the
	// one that existed keeps its own.
	requirePerm(t, filepath.Join(dst, "existing"), 0o700)
	requirePerm(t, filepath.Join(dst, "existing", "made"), 0o711)
	requirePerm(t, filepath.Join(dst, "new"), 0o750)
	requirePerm(t, filepath.Join(dst, "readonly"), 0o500)
	requirePerm(t, filepath.Join(dst, "late"), 0o701)
	requirePerm(t, filepath.Join(dst, "locked"), 0o000)
	require.NoError(t, os.Chmod(filepath.Join(dst, "locked"), 0o700))
	requirePerm(t, filepath.Join(dst, "locked", "inner"), 0o700)
	for _, file := range []string{"new/file.txt", "readonly/file.txt", "locked/inner/file.txt", "late/file.txt"} {
		data, err := os.ReadFile(filepath.Join(dst, filepath.FromSlash(file)))
		require.NoError(t, err)
		require.Equal(t, "x", string(data), file)
	}
}

func TestExtractArchive_appliesRecordedModes_whenExtractionFailsLater(t *testing.T) {
	// Given a stream that creates a directory and then names an entry the
	// extraction refuses.
	dst := t.TempDir()
	stream := writeTar(t,
		&tar.Header{Name: "made/", Typeflag: tar.TypeDir, Mode: 0o700},
		&tar.Header{Name: "made/escape", Typeflag: tar.TypeSymlink, Linkname: "../../outside"},
	)

	// When it is extracted, then the error is reported and the directory the
	// copy created still has its recorded bits, not the creation default.
	require.Error(t, ExtractArchive(stream, dst))
	requirePerm(t, filepath.Join(dst, "made"), 0o700)
}

func TestExtractArchive_refusesRecordedMode_whenCreatedDirectoryIsReplaced(t *testing.T) {
	// Given a directory the copy creates, replaced by another directory
	// before the extraction ends.
	dst := t.TempDir()
	stream := writeTar(t,
		&tar.Header{Name: "made/", Typeflag: tar.TypeDir, Mode: 0o777},
		&tar.Header{Name: "after.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
	)
	archiveBeforeRegularOpen = func(target string) {
		if filepath.Base(target) != "after.txt" {
			return
		}
		require.NoError(t, os.Rename(filepath.Join(dst, "made"), filepath.Join(dst, "moved")))
		require.NoError(t, os.Mkdir(filepath.Join(dst, "made"), 0o700))
		require.NoError(t, os.Chmod(filepath.Join(dst, "made"), 0o700))
	}
	t.Cleanup(func() { archiveBeforeRegularOpen = nil })

	// When it is extracted, then the replacement keeps its mode and the copy
	// reports the change.
	err := ExtractArchive(stream, dst)
	require.ErrorContains(t, err, "changed while the archive was extracted")
	requirePerm(t, filepath.Join(dst, "made"), 0o700)
}
