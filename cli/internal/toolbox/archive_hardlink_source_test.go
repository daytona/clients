// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const notExtractedFromArchive = "not a file extracted from this archive"

type tarEntry struct {
	header  *tar.Header
	content string
}

func tarOf(t *testing.T, entries ...tarEntry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, entry := range entries {
		entry.header.Size = int64(len(entry.content))
		if err := tw.WriteHeader(entry.header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(entry.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func regular(name, content string) tarEntry {
	return tarEntry{header: &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644}, content: content}
}

func hardLink(name, source string) tarEntry {
	return tarEntry{header: &tar.Header{Name: name, Typeflag: tar.TypeLink, Linkname: source, Mode: 0o644}}
}

// eachHardLinkMode runs fn once making real hard links and once through the
// copy fallback used where links cannot be made.
func eachHardLinkMode(t *testing.T, fn func(t *testing.T)) {
	t.Helper()
	for _, copyLinks := range []bool{false, true} {
		name := "link"
		if copyLinks {
			name = "copy"
		}
		t.Run(name, func(t *testing.T) {
			archiveCopyHardLinks = copyLinks
			t.Cleanup(func() { archiveCopyHardLinks = false })
			fn(t)
		})
	}
}

func requireMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s was written: %v", path, err)
	}
}

func requireContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s holds %q, want %q", path, got, want)
	}
}

func TestExtractArchive_refusesHardLinkToFileItDidNotWrite(t *testing.T) {
	eachHardLinkMode(t, func(t *testing.T) {
		// Given a destination that already holds a file
		dst := t.TempDir()
		existing := filepath.Join(dst, ".env")
		if err := os.WriteFile(existing, []byte("local"), 0o600); err != nil {
			t.Fatal(err)
		}
		stream := tarOf(t,
			tarEntry{header: &tar.Header{Name: "src/", Typeflag: tar.TypeDir, Mode: 0o755}},
			hardLink("src/copied.txt", ".env"),
		)

		// When an archive names that file as a hard link source
		err := ExtractArchive(stream, dst)

		// Then the entry is refused, no second name exists and the file is untouched
		if err == nil || !strings.Contains(err.Error(), notExtractedFromArchive) {
			t.Fatalf("hard link to an existing file accepted: %v", err)
		}
		requireMissing(t, filepath.Join(dst, "src", "copied.txt"))
		requireContent(t, existing, "local")
	})
}

func TestExtractArchive_linksFilesOfTheSameArchive(t *testing.T) {
	eachHardLinkMode(t, func(t *testing.T) {
		// Given a destination holding a file the archive writes again
		dst := t.TempDir()
		if err := os.WriteFile(filepath.Join(dst, "replaced.txt"), []byte("local"), 0o600); err != nil {
			t.Fatal(err)
		}
		stream := tarOf(t,
			regular("file.txt", "payload"),
			hardLink("first.txt", "file.txt"),
			hardLink("second.txt", "first.txt"),
			regular("replaced.txt", "archived"),
			hardLink("replaced-link.txt", "replaced.txt"),
		)

		// When extracted
		if err := ExtractArchive(stream, dst); err != nil {
			t.Fatal(err)
		}

		// Then every link holds the content the archive wrote
		requireContent(t, filepath.Join(dst, "first.txt"), "payload")
		requireContent(t, filepath.Join(dst, "second.txt"), "payload")
		requireContent(t, filepath.Join(dst, "replaced-link.txt"), "archived")
	})
}

func TestExtractArchive_refusesHardLinkSourceReplacedAfterItsCheck(t *testing.T) {
	eachHardLinkMode(t, func(t *testing.T) {
		// Given a destination file, and a written source that becomes a
		// second name of it once the source has been checked
		dst := t.TempDir()
		existing := filepath.Join(dst, "existing.txt")
		if err := os.WriteFile(existing, []byte("local"), 0o600); err != nil {
			t.Fatal(err)
		}
		probe := filepath.Join(t.TempDir(), "probe")
		if err := os.Link(existing, probe); err != nil {
			t.Skipf("hard links unavailable: %v", err)
		}
		archiveBeforeHardLink = func(source string) {
			if err := os.Remove(source); err != nil {
				t.Error(err)
			}
			if err := os.Link(existing, source); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(func() { archiveBeforeHardLink = nil })
		stream := tarOf(t, regular("file.txt", "payload"), hardLink("copy.txt", "file.txt"))

		// When extracted
		err := ExtractArchive(stream, dst)

		// Then the link is refused and leaves no name for the existing file
		if err == nil || !strings.Contains(err.Error(), notExtractedFromArchive) {
			t.Fatalf("replaced hard link source accepted: %v", err)
		}
		requireMissing(t, filepath.Join(dst, "copy.txt"))
		requireContent(t, existing, "local")
	})
}

func TestKnownFileIdentity_refusesIDsThatNameNoSingleFile(t *testing.T) {
	all := ^uint64(0)
	for _, id := range []struct{ high, low uint64 }{{0, 0}, {0, all}, {all, all}} {
		sentinel := fileIdentity{volume: 7, high: id.high, low: id.low}
		_, ok := windowsFileIdentity(7, id.high, id.low)
		if ok {
			t.Fatalf("Windows file ID %x:%x accepted as an identity", id.high, id.low)
		}
		// Even a recorded identity equal to the ID does not match it.
		if (extractedFiles{sentinel: {}}).has(sentinel, ok) {
			t.Fatalf("Windows file ID %x:%x matched", id.high, id.low)
		}
	}
	for _, id := range []struct{ high, low uint64 }{{0, 1}, {0, all - 1}, {1, 0}, {all, 0}} {
		got, ok := windowsFileIdentity(7, id.high, id.low)
		if !ok || got != (fileIdentity{volume: 7, high: id.high, low: id.low}) {
			t.Fatalf("Windows file ID %x:%x refused", id.high, id.low)
		}
	}
	if _, ok := unixFileIdentity(7, 0); ok {
		t.Fatal("inode 0 accepted as an identity")
	}
	for _, inode := range []uint64{1, all} {
		got, ok := unixFileIdentity(7, inode)
		if !ok || got != (fileIdentity{volume: 7, low: inode}) {
			t.Fatalf("inode %x refused", inode)
		}
	}
}
