// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package dockerignore

import (
	"os"
	"strings"
)

// fileIdentity names one file on the machine: its device and inode on Unix, its volume serial
// number and file ID on Windows (128 bits where the volume reports them, else the 64-bit file
// index in low).
type fileIdentity struct {
	device, high, low uint64
}

// unixFileIdentity is the identity of inode on device; false for inode 0, which a file system
// reports when it has no inode numbers.
func unixFileIdentity(device, inode uint64) (fileIdentity, bool) {
	if inode == 0 {
		return fileIdentity{}, false
	}
	return fileIdentity{device: device, low: inode}, true
}

// windowsFileIdentity is the identity of file ID (high, low) on volume, a 128-bit ID or a 64-bit
// index in low; false when the ID names no single file: zero, which a volume without file IDs
// reports, and all ones in either width, which Windows reports for a file whose ID cannot be
// given in the width asked for.
func windowsFileIdentity(volume, high, low uint64) (fileIdentity, bool) {
	if (high == 0 && (low == 0 || low == ^uint64(0))) || (high == ^uint64(0) && low == ^uint64(0)) {
		return fileIdentity{}, false
	}
	return fileIdentity{device: volume, high: high, low: low}, true
}

// identityOf reads the identity of the file at path, following a final link when follow is set.
// A test seam.
var identityOf = readFileIdentity

// mayBeSameEntry reports whether the entry other may be the one path opens, for finding the name a
// directory lists. Links are compared, not followed. Without usable identities on both, two entries
// whose names differ only in case (sameCase) count as the same: a name that opens an entry but is
// not listed can only be such an alias. Any other pair is compared as sameFile does.
func mayBeSameEntry(path, other string, sameCase bool) bool {
	if _, err := os.Lstat(path); err != nil {
		return false
	}
	if _, err := os.Lstat(other); err != nil {
		return false
	}
	pathID, pathKnown := identityOf(path, false)
	otherID, otherKnown := identityOf(other, false)
	if pathKnown && otherKnown {
		return pathID == otherID
	}
	return sameCase || sameFile(path, other, false)
}

// toExtendedLengthPath turns a clean absolute Windows path into its extended-length form
// (`\\?\C:\x`, `\\?\UNC\server\share\x`), which Win32 file functions accept at any length. Any
// other path is returned as it is.
func toExtendedLengthPath(path string) string {
	switch {
	case strings.HasPrefix(path, `\\?\`), strings.HasPrefix(path, `\\.\`):
		return path
	case strings.HasPrefix(path, `\\`):
		return `\\?\UNC\` + path[2:]
	case len(path) >= 3 && path[1] == ':' && path[2] == '\\':
		return `\\?\` + path
	}
	return path
}

// sameFile reports whether two paths are the same file. Their identities decide when both name a
// single file; otherwise the paths are compared with every link resolved, and two entries of which
// one is a link, compared without following it, are never the same.
func sameFile(first, second string, follow bool) bool {
	stat := os.Stat
	if !follow {
		stat = os.Lstat
	}
	firstInfo, err := stat(first)
	if err != nil {
		return false
	}
	secondInfo, err := stat(second)
	if err != nil {
		return false
	}
	firstID, firstKnown := identityOf(first, follow)
	secondID, secondKnown := identityOf(second, follow)
	if firstKnown && secondKnown {
		return firstID == secondID
	}
	if !follow && (firstInfo.Mode()&os.ModeSymlink != 0 || secondInfo.Mode()&os.ModeSymlink != 0) {
		return false
	}
	firstReal, err := RealPath(first)
	if err != nil {
		return false
	}
	secondReal, err := RealPath(second)
	return err == nil && firstReal == secondReal
}
