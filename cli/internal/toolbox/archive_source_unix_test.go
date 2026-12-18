// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package toolbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestArchiveDirectory_refusesAnEntryReplacedByAFIFO_withoutBlocking(t *testing.T) {
	dir, _ := archiveFixture(t)

	_, err := archiveWithSwap(t, dir, "kept.txt", func(current string) error {
		if err := os.Remove(current); err != nil {
			return err
		}
		return unix.Mkfifo(current, 0o644)
	})

	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
}

func TestArchiveDirectory_refusesAFIFOListedByTheWalk_asAnUnsupportedEntry(t *testing.T) {
	dir, _ := archiveFixture(t)
	fifo := filepath.Join(dir, "sub", "pipe")
	require.NoError(t, unix.Mkfifo(fifo, 0o644))

	_, err := archiveWithSwap(t, dir, "kept.txt", func(string) error { return nil })

	require.ErrorContains(t, err, "unsupported entry "+fifo+" (only regular files, directories, and symlinks can be archived)")
}

func TestArchiveDirectory_returnsAnEMFILEOpenFailure_asIs(t *testing.T) {
	dir, _ := archiveFixture(t)
	archiveOpenSource = func(*os.Root, string) (*os.File, error) {
		return nil, &os.PathError{Op: "openat", Path: "sub/kept.txt", Err: unix.EMFILE}
	}
	t.Cleanup(func() { archiveOpenSource = openArchiveRegular })

	_, err := archiveWithSwap(t, dir, "kept.txt", func(string) error { return nil })

	require.ErrorIs(t, err, unix.EMFILE)
	require.NotContains(t, err.Error(), "changed while the directory was being archived")
}

func TestArchiveDirectory_refusesAnEntryReplacedByASymlinkLoop_afterTheWalk(t *testing.T) {
	dir, _ := archiveFixture(t)

	_, err := archiveWithSwap(t, dir, "kept.txt", func(current string) error {
		if err := os.Remove(current); err != nil {
			return err
		}
		return os.Symlink("kept.txt", current)
	})

	require.ErrorIs(t, err, unix.ELOOP)
	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
}
