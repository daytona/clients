// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package toolbox

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// openArchiveRegular opens a regular entry of a directory being archived
// without blocking on a FIFO. os.Root opens every path component with
// O_NOFOLLOW, but when that fails on a symbolic link (the entry's own name
// included) it reads the link and follows it itself if the target stays
// inside the directory; a link that leaves it fails with os.Root's path
// escape error, and a link loop with ELOOP. A followed link opens another
// file, which the caller refuses by comparing the opened file with the one
// the walk listed.
func openArchiveRegular(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}

// archiveEntryReplaced reports whether an lstat or open error means the
// entry is gone or is no longer a regular file: removed (or a dangling
// link), a link loop, a parent that is no longer a directory, or a socket.
// ELOOP and EMLINK are what an O_NOFOLLOW open of a symbolic link returns
// (EMLINK on FreeBSD); os.Root returns them when the link cannot be followed
// (a loop) or is gone before it can read it. ENXIO (Linux) and EOPNOTSUPP
// (macOS and the BSDs) are the open of a socket.
func archiveEntryReplaced(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) ||
		errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ENXIO) || errors.Is(err, unix.EOPNOTSUPP)
}

// sameWalkedEntry reports whether walked, the lstat of an entry, is the file
// the walk reported as info (itself an lstat).
func sameWalkedEntry(walked, info os.FileInfo) bool {
	return os.SameFile(walked, info)
}

// sameOpenedFile reports whether the opened file, whose fstat is opened, is
// the entry the walk listed as walked.
func sameOpenedFile(_ *os.File, opened, walked os.FileInfo) (bool, error) {
	return os.SameFile(opened, walked), nil
}
