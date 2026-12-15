// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build windows

package toolbox

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var volumeQualifiedLinkTargets = []string{
	"C:..", `C:..\x`, "D:x", `C:dir\x`,
	// A leading `.\` or separator is cleaned away before the link is written.
	`.\C:..`, "./D:x", `\C:..`, "/C:..", `.\C:dir\x`, `\D:x`,
	// An alternate data stream of a file inside the destination.
	"x:stream",
}

// requireLinkSupportOrSkip skips where links cannot be created or are not
// reported as links (no symlink privilege, some Windows emulators).
func requireLinkSupportOrSkip(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Symlink("x", "probe"); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if info, err := os.Lstat(filepath.Join(dir, "probe")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Skipf("symlinks not reported as links: %v", err)
	}
}

func TestExtractArchive_refusesVolumeQualifiedLinkTargets(t *testing.T) {
	t.Parallel()

	for _, target := range volumeQualifiedLinkTargets {
		for kind, typeflag := range map[string]byte{"symlink": tar.TypeSymlink, "hardlink": tar.TypeLink} {
			t.Run(kind+"/"+target, func(t *testing.T) {
				t.Parallel()

				// Given a link entry whose target carries a volume name.
				dst := t.TempDir()
				stream := writeTar(t,
					&tar.Header{Name: "x", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
					&tar.Header{Name: "link", Typeflag: typeflag, Linkname: target},
				)

				// When extracted, then it is refused and no link is written.
				err := ExtractArchive(stream, dst)
				if err == nil || !strings.Contains(err.Error(), "refused") {
					t.Fatalf("link to %q accepted: %v", target, err)
				}
				if _, statErr := os.Lstat(filepath.Join(dst, "link")); !os.IsNotExist(statErr) {
					t.Fatalf("link to %q written: %v", target, statErr)
				}
			})
		}
	}
}

func TestArchiveDirectory_refusesVolumeQualifiedLinkTargets(t *testing.T) {
	t.Parallel()

	for _, target := range volumeQualifiedLinkTargets {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			// Given a directory holding a link whose target carries a volume name.
			requireLinkSupportOrSkip(t)
			src := t.TempDir()
			if err := os.Symlink(target, filepath.Join(src, "link")); err != nil {
				t.Fatal(err)
			}

			// When it is archived, then the link is refused at the source.
			archive, err := ArchiveDirectory(src)
			if err != nil {
				t.Fatal(err)
			}
			defer archive.Close()
			_, err = io.Copy(io.Discard, archive)
			if err == nil || !strings.Contains(err.Error(), "volume-qualified") {
				t.Fatalf("link to %q archived: %v", target, err)
			}
		})
	}
}

func TestExtractArchive_keepsRelativeLinksInsideDestination(t *testing.T) {
	t.Parallel()

	// Given a relative link to a sibling inside the destination.
	requireLinkSupportOrSkip(t)
	dst := t.TempDir()
	stream := writeTar(t,
		&tar.Header{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755},
		&tar.Header{Name: "dir/x", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
		&tar.Header{Name: "dir/link", Typeflag: tar.TypeSymlink, Linkname: "x"},
	)

	// When extracted, then the link is created with its relative target.
	if err := ExtractArchive(stream, dst); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(dst, "dir", "link")); err != nil || target != "x" {
		t.Fatalf("relative link not kept: %q %v", target, err)
	}
}

func TestWrittenLinkTarget_refusesAVolumeNameLeftByCleaning(t *testing.T) {
	t.Parallel()

	// Given a destination path whose last element is drive-relative once the
	// link directory is taken off it.
	for resolved, want := range map[string]string{
		`C:\dst\x`:        "x",
		`C:\dst\sub\x`:    `sub\x`,
		`C:\dst\C:..`:     "",
		`C:\dst\D:x`:      "",
		`C:\dst\C:dir\x`:  "",
		`C:\dst\x:stream`: "",
	} {
		// When the written target is computed, then a volume name is refused.
		got, err := writtenLinkTarget(`C:\dst`, resolved)
		if want == "" {
			if err == nil {
				t.Errorf("writtenLinkTarget(%q) = %q, want a refusal", resolved, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("writtenLinkTarget(%q) = %q, %v, want %q", resolved, got, err, want)
		}
	}
}
