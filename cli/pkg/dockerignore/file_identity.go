// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package dockerignore

import "os"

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
