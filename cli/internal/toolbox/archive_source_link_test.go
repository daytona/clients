// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"archive/tar"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
)

// archiveNames reads every entry name of the archive of dir.
func archiveNames(t *testing.T, dir string) []string {
	t.Helper()
	rc, err := ArchiveDirectory(dir)
	require.NoError(t, err)
	defer rc.Close()
	var names []string
	tr := tar.NewReader(rc)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return names
		}
		require.NoError(t, err)
		names = append(names, header.Name)
	}
}

func walkedNames(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	require.NoError(t, WalkArchiveEntries(dir, nil, func(rel, _ string, _ os.FileInfo) error {
		names = append(names, rel)
		return nil
	}))
	sort.Strings(names)
	return names
}

func TestArchiveDirectory_archivesLinkedDirectoryContent_whenSourceIsSymlink(t *testing.T) {
	// Given a directory with a file, a subdirectory and a relative link, and
	// a symbolic link to that directory.
	dir := filepath.Join(t.TempDir(), "project")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("bb"), 0o644))
	link := filepath.Join(t.TempDir(), "alias")
	requireSymlinkOrSkip(t, dir, link)
	inner := filepath.Join(dir, "inner-link")
	requireSymlinkOrSkip(t, "sub", inner)

	// When the link is archived, without a trailing separator.
	got := archiveNames(t, link)

	// Then the archive holds the directory's entries, as for the directory
	// itself, and the link inside it stays a link.
	want := archiveNames(t, dir)
	require.Equal(t, []string{"a.txt", "inner-link", "sub/", "sub/b.txt"}, want)
	require.Equal(t, want, got)
	require.Equal(t, walkedNames(t, dir), walkedNames(t, link))

	// And the extracted tree carries the content.
	rc, err := ArchiveDirectory(link)
	require.NoError(t, err)
	defer rc.Close()
	dst := t.TempDir()
	require.NoError(t, ExtractArchive(rc, dst))
	data, err := os.ReadFile(filepath.Join(dst, "sub", "b.txt"))
	require.NoError(t, err)
	require.Equal(t, "bb", string(data))
	target, err := os.Readlink(filepath.Join(dst, "inner-link"))
	require.NoError(t, err)
	require.Equal(t, "sub", target)
}

func TestArchiveDirectory_followsOnlyTheSourceLink_whenLinkPointsAtLink(t *testing.T) {
	// Given a link to a link to a directory.
	dir := filepath.Join(t.TempDir(), "project")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	first := filepath.Join(t.TempDir(), "first")
	requireSymlinkOrSkip(t, dir, first)
	second := filepath.Join(t.TempDir(), "second")
	requireSymlinkOrSkip(t, first, second)

	// When the outer link is archived, then the directory's content is.
	require.Equal(t, []string{"a.txt"}, archiveNames(t, second))
}

func TestArchiveDirectory_refusesSourceLinkToFile(t *testing.T) {
	// Given a link to a regular file.
	file := filepath.Join(t.TempDir(), "file.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	link := filepath.Join(t.TempDir(), "alias")
	requireSymlinkOrSkip(t, file, link)

	// When archived, then it is refused as not a directory.
	_, err := ArchiveDirectory(link)
	require.ErrorContains(t, err, "is not a directory")
}
