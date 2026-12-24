// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"archive/tar"
	"fmt"
	"os"
)

// archiveBeforeHardLink runs once a hard link entry's source has been
// checked, just before the link (or its copy) is made: a test seam for a
// source replaced in between.
var archiveBeforeHardLink func(source string)

// archiveCopyHardLinks, when set, makes the extraction copy hard link
// sources instead of linking them: a test seam for the copy fallback.
var archiveCopyHardLinks bool

// fileIdentity names one file on the machine: its device and inode on Unix,
// its volume serial number and file ID on Windows (128 bits where the volume
// reports them, else the 64-bit file index in low).
type fileIdentity struct {
	volume    uint64
	high, low uint64
}

// unixFileIdentity is the identity of inode on device; false for inode 0,
// which a file system reports when it has no inode numbers.
func unixFileIdentity(device, inode uint64) (fileIdentity, bool) {
	if inode == 0 {
		return fileIdentity{}, false
	}
	return fileIdentity{volume: device, low: inode}, true
}

// windowsFileIdentity is the identity of file ID (high, low) on volume, a
// 128-bit ID or a 64-bit index in low; false when the ID names no single
// file: zero, which a volume without file IDs reports, and all ones in either
// width, which Windows reports for a file whose ID cannot be given in the
// width asked for.
func windowsFileIdentity(volume, high, low uint64) (fileIdentity, bool) {
	if (high == 0 && (low == 0 || low == ^uint64(0))) || (high == ^uint64(0) && low == ^uint64(0)) {
		return fileIdentity{}, false
	}
	return fileIdentity{volume: volume, high: high, low: low}, true
}

// extractedFiles holds the identity of every regular file an extraction
// wrote. A hard link entry may only point at one of them, so an archive can
// never make a new name for a file the destination already held.
type extractedFiles map[fileIdentity]struct{}

// add records the open file as written by the extraction. A file whose
// volume reports no identity is not recorded, so it can be no link source.
func (w extractedFiles) add(file *os.File) error {
	id, ok, err := openedFileIdentity(file)
	if err != nil {
		return fmt.Errorf("identify %s: %w", file.Name(), err)
	}
	if ok {
		w[id] = struct{}{}
	}
	return nil
}

func (w extractedFiles) has(id fileIdentity, ok bool) bool {
	if !ok {
		return false
	}
	_, found := w[id]
	return found
}

// hardLinkSourceNotExtracted is the error of a hard link entry whose source
// is not a file this extraction wrote.
func hardLinkSourceNotExtracted(header *tar.Header) error {
	return fmt.Errorf("tar hard link %s -> %s: the target is not a file extracted from this archive", header.Name, header.Linkname)
}
