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

// sameWalkedEntry reports whether walked, the lstat of an entry, can stand
// for the file the walk reported as info. A directory listing on a volume
// without object IDs (ReFS, FAT, exFAT) carries no file identity, so info
// cannot be compared with walked; walked is read through a handle opened on
// the entry itself when the walk reports it, and is the identity the opened
// file is compared with.
func sameWalkedEntry(walked, info os.FileInfo) bool {
	return walked.Mode().Type() == info.Mode().Type()
}

// sameOpenedFile reports whether the opened file, whose fstat is opened, is
// the entry the walk listed as walked: same volume and file index. A volume
// that reports a zero file index has no stable identity to compare; there
// the opened file must have the size and modification time walked has. A
// failure to read the opened file's index is returned as it is.
func sameOpenedFile(file *os.File, opened, walked os.FileInfo) (bool, error) {
	if !os.SameFile(opened, walked) {
		return false, nil
	}
	var d windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &d); err != nil {
		return false, &os.PathError{Op: "GetFileInformationByHandle", Path: file.Name(), Err: err}
	}
	if d.FileIndexHigh == 0 && d.FileIndexLow == 0 {
		return sameUnidentifiedFile(opened, walked), nil
	}
	return true, nil
}
