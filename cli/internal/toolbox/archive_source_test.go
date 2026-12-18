// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// outsideContent is the content of a file outside the archived directory.
const outsideContent = "outside-content-that-must-not-be-archived"

// archiveWithSwap archives dir, running swap on the regular entry named
// victim once the walk has listed it and before it is opened, and returns
// the archive bytes read and the archive's error. swap runs on the archive's
// goroutine; its error fails the test once the archive ends.
func archiveWithSwap(t *testing.T, dir, victim string, swap func(current string) error) ([]byte, error) {
	t.Helper()
	swapped := false
	var swapErr error
	archiveBeforeSourceOpen = func(current string) {
		if filepath.Base(current) == victim {
			swapped = true
			swapErr = swap(current)
		}
	}
	t.Cleanup(func() { archiveBeforeSourceOpen = nil })
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		rc, err := ArchiveDirectory(dir)
		if err != nil {
			done <- result{err: err}
			return
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		done <- result{data: data, err: err}
	}()
	select {
	case r := <-done:
		require.True(t, swapped, "the walk never listed %s", victim)
		require.NoError(t, swapErr)
		return r.data, r.err
	case <-time.After(10 * time.Second):
		t.Fatal("archiving blocked on the replaced entry")
		return nil, nil
	}
}

func archiveFixture(t *testing.T) (dir, outside string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "src")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "kept.txt"), []byte(strings.Repeat("k", len(outsideContent))), 0o644))
	outside = filepath.Join(t.TempDir(), "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte(outsideContent), 0o600))
	return dir, outside
}

func TestArchiveDirectory_refusesAnEntryReplacedByASymlink_afterTheWalk(t *testing.T) {
	dir, outside := archiveFixture(t)
	requireSymlinkOrSkip(t, outside, filepath.Join(t.TempDir(), "probe"))

	data, err := archiveWithSwap(t, dir, "kept.txt", func(current string) error {
		if err := os.Remove(current); err != nil {
			return err
		}
		return os.Symlink(outside, current)
	})

	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
	require.NotContains(t, string(data), outsideContent)
}

func TestArchiveDirectory_refusesAnEntryReplacedByAnotherFile_afterTheWalk(t *testing.T) {
	dir, _ := archiveFixture(t)

	data, err := archiveWithSwap(t, dir, "kept.txt", func(current string) error {
		replacement := filepath.Join(filepath.Dir(current), "replacement")
		if err := os.WriteFile(replacement, []byte(outsideContent), 0o644); err != nil {
			return err
		}
		if err := os.Remove(current); err != nil {
			return err
		}
		return os.Rename(replacement, current)
	})

	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
	require.NotContains(t, string(data), outsideContent)
}

func TestArchiveDirectory_refusesAnEntryRemoved_afterTheWalk(t *testing.T) {
	dir, _ := archiveFixture(t)

	_, err := archiveWithSwap(t, dir, "kept.txt", os.Remove)

	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
}

func TestArchiveDirectory_archivesTheOpenedSize_whenAnEntryGrewInPlace_afterTheWalk(t *testing.T) {
	dir, _ := archiveFixture(t)
	grown := strings.Repeat("k", len(outsideContent)) + ", and then some more"

	data, err := archiveWithSwap(t, dir, "kept.txt", func(current string) error {
		return os.WriteFile(current, []byte(grown), 0o644)
	})

	require.NoError(t, err)
	tr := tar.NewReader(bytes.NewReader(data))
	contents := map[string]string{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		body, err := io.ReadAll(tr)
		require.NoError(t, err)
		contents[header.Name] = string(body)
	}
	require.Equal(t, map[string]string{"sub/": "", "sub/kept.txt": grown}, contents)
}

func TestArchiveDirectory_refusesAnEntryWhoseParentWasRedirected_afterTheWalk(t *testing.T) {
	dir, _ := archiveFixture(t)
	elsewhere := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(elsewhere, "kept.txt"), []byte(outsideContent), 0o600))
	requireSymlinkOrSkip(t, elsewhere, filepath.Join(t.TempDir(), "probe"))

	data, err := archiveWithSwap(t, dir, "kept.txt", func(current string) error {
		parent := filepath.Dir(current)
		if err := os.Rename(parent, parent+".moved"); err != nil {
			return err
		}
		return os.Symlink(elsewhere, parent)
	})

	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
	require.NotContains(t, string(data), outsideContent)
}

func TestArchiveDirectory_refusesAnEntryReplacedByASymlinkInsideTheDirectory_afterTheWalk(t *testing.T) {
	dir, _ := archiveFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.txt"), []byte(outsideContent), 0o600))
	requireSymlinkOrSkip(t, "other.txt", filepath.Join(t.TempDir(), "probe"))

	_, err := archiveWithSwap(t, dir, "kept.txt", func(current string) error {
		if err := os.Remove(current); err != nil {
			return err
		}
		return os.Symlink(filepath.Join("..", "other.txt"), current)
	})

	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
}

func TestArchiveDirectory_refusesAnEntryCutShort_afterTheOpen(t *testing.T) {
	dir, _ := archiveFixture(t)
	archiveAfterSourceOpen = func(current string) {
		if filepath.Base(current) == "kept.txt" {
			_ = os.Truncate(current, 3)
		}
	}
	t.Cleanup(func() { archiveAfterSourceOpen = nil })

	rc, err := ArchiveDirectory(dir)
	require.NoError(t, err)
	_, err = io.ReadAll(rc)
	_ = rc.Close()

	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
}

func TestArchiveSource_knowsTheRootsEscapeError(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	require.NotNil(t, newArchiveSource(root).escapes)
}

func TestArchiveDirectory_archivesAnUntouchedDirectory(t *testing.T) {
	dir, _ := archiveFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "top.txt"), []byte("top"), 0o644))

	rc, err := ArchiveDirectory(dir)
	require.NoError(t, err)
	data, err := io.ReadAll(rc)
	_ = rc.Close()

	require.NoError(t, err)
	tr := tar.NewReader(bytes.NewReader(data))
	contents := map[string]string{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		body, err := io.ReadAll(tr)
		require.NoError(t, err)
		contents[header.Name] = string(body)
	}
	require.Equal(t, map[string]string{"sub/": "", "sub/kept.txt": strings.Repeat("k", len(outsideContent)), "top.txt": "top"}, contents)
}

func TestArchiveDirectory_endsAFailedArchiveWithoutTheTarTrailer(t *testing.T) {
	dir, _ := archiveFixture(t)
	archiveBeforeSourceOpen = func(current string) {
		if filepath.Base(current) == "kept.txt" {
			_ = os.Remove(current)
		}
	}
	t.Cleanup(func() { archiveBeforeSourceOpen = nil })

	rc, err := ArchiveDirectory(dir)
	require.NoError(t, err)
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		if _, err = tr.Next(); err != nil {
			break
		}
	}

	require.NotErrorIs(t, err, io.EOF, "a tar reader must see the failure, not a clean end of archive")
	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
}

func TestSameUnidentifiedFile_comparesSizeAndModificationTime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	require.NoError(t, os.WriteFile(path, []byte("abc"), 0o644))
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	require.NoError(t, os.Chtimes(path, when, when))
	walked, err := os.Lstat(path)
	require.NoError(t, err)

	same, err := os.Lstat(path)
	require.NoError(t, err)
	require.True(t, sameUnidentifiedFile(same, walked))

	require.NoError(t, os.WriteFile(path, []byte("abcd"), 0o644))
	require.NoError(t, os.Chtimes(path, when, when))
	resized, err := os.Lstat(path)
	require.NoError(t, err)
	require.False(t, sameUnidentifiedFile(resized, walked))

	require.NoError(t, os.WriteFile(path, []byte("xyz"), 0o644))
	require.NoError(t, os.Chtimes(path, when, when.Add(time.Second)))
	touched, err := os.Lstat(path)
	require.NoError(t, err)
	require.False(t, sameUnidentifiedFile(touched, walked))
}
