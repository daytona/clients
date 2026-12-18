// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

// errArchiveEntryNotRegular is the open error of an entry that is no longer
// a regular file.
var errArchiveEntryNotRegular = errors.New("no longer a regular file")

// openArchiveRegular opens a regular entry of a directory being archived.
// Windows has no no-follow open: the entry must still be a regular file, and
// the caller compares the opened file with the one the walk listed.
func openArchiveRegular(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", name, errArchiveEntryNotRegular)
	}
	return root.Open(name)
}

// archiveEntryReplaced reports whether an lstat or open error means the
// entry is gone or is no longer a regular file.
func archiveEntryReplaced(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, errArchiveEntryNotRegular) ||
		errors.Is(err, windows.ERROR_PATH_NOT_FOUND) || errors.Is(err, windows.ERROR_DIRECTORY) ||
		errors.Is(err, windows.ERROR_CANT_RESOLVE_FILENAME)
}
