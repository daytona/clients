// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build windows

package toolbox

import (
	"archive/tar"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// openDirectoryIn opens (and with create, makes) the directory name inside
// parent. A symlink or junction at name is refused, never followed. created
// is the directory's information when this call made it, else nil.
func openDirectoryIn(parent *os.Root, name string, target string, create bool) (dir *os.Root, created os.FileInfo, err error) {
	info, err := parent.Lstat(name)
	made := false
	if errors.Is(err, fs.ErrNotExist) {
		if !create {
			return nil, nil, fs.ErrNotExist
		}
		mkErr := parent.Mkdir(name, 0o755)
		if mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return nil, nil, fmt.Errorf("create %s: %w", target, mkErr)
		}
		made = mkErr == nil
		info, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("stat %s: %w", target, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0 {
		return nil, nil, fmt.Errorf("refusing to extract through symlink %s", target)
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("%s exists and is not a directory", target)
	}
	dir, err = parent.OpenRoot(name)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", target, err)
	}
	// OpenRoot follows a link swapped in after the Lstat above; accept the
	// handle only if it is the directory that was checked.
	opened, err := dir.Stat(".")
	if err != nil {
		_ = dir.Close()
		return nil, nil, fmt.Errorf("stat %s: %w", target, err)
	}
	if !os.SameFile(info, opened) {
		_ = dir.Close()
		return nil, nil, fmt.Errorf("refusing to extract through symlink %s (replaced while opening)", target)
	}
	if made {
		created = info
	}
	return dir, created, nil
}

// openRegularIn creates a fresh file at name inside parent. An existing
// regular file is removed first and the new one is created with FILE_CREATE
// (O_EXCL), so a hard-linked sibling keeps its content and a link planted in
// between fails the create instead of being written through.
func openRegularIn(parent *os.Root, name string, target string, mode os.FileMode) (*os.File, error) {
	switch err := requireRegularIn(parent, name, target); {
	case err == nil:
		if err := parent.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return nil, err
	}
	return parent.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
}

func requireRegularIn(parent *os.Root, name string, target string) error {
	info, err := parent.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fs.ErrNotExist
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0 {
		return fmt.Errorf("refusing to write through symlink %s", target)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s exists and is not a regular file", target)
	}
	return nil
}

// removeNonDirectoryIn clears name for a new link; a directory there is an
// error, as unlinkat(2) makes it on Unix.
func removeNonDirectoryIn(parent *os.Root, name string, target string) error {
	info, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%s exists and is a directory", target)
	}
	if err := parent.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// copyHardLinkTargetIn writes a copy of the hard link source where the link
// could not be made. The source is checked on the open handle: it must be a
// regular file this extraction wrote. The copy is recorded as written.
func copyHardLinkTargetIn(sourceParent *os.Root, sourceBase string, destParent *os.Root, destBase string, source string, target string, mode os.FileMode, header *tar.Header, written extractedFiles) error {
	input, err := sourceParent.Open(sourceBase)
	if err != nil {
		return fmt.Errorf("open %s: %w", source, err)
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", source, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("hard link source %s is not a regular file", source)
	}
	id, ok, err := openedFileIdentity(input)
	if err != nil {
		return fmt.Errorf("identify %s: %w", source, err)
	}
	if !written.has(id, ok) {
		return hardLinkSourceNotExtracted(header)
	}
	output, err := openRegularIn(destParent, destBase, target, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", target, err)
	}
	if err := written.add(output); err != nil {
		_ = output.Close()
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return fmt.Errorf("write %s: %w", target, err)
	}
	if err := output.Close(); err != nil {
		return fmt.Errorf("close %s: %w", target, err)
	}
	return nil
}

// extractedFileIn reports whether name inside parent is a regular file this
// extraction wrote, by the identity of the file it opens.
func extractedFileIn(parent *os.Root, name string, written extractedFiles) (bool, error) {
	file, err := parent.Open(name)
	if err != nil {
		return false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	id, ok, err := openedFileIdentity(file)
	if err != nil {
		return false, err
	}
	return written.has(id, ok), nil
}

// fileIDInfo is FILE_ID_INFO, the 128-bit file ID of a file.
type fileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

// openedFileIdentity is the volume serial number and file ID of an open
// file: the 128-bit ID where the volume reports a nonzero one (it is unique
// on ReFS, whose 64-bit index may not be), else the 64-bit file index. An ID
// that names no single file (windowsFileIdentity) is no identity (ok false).
func openedFileIdentity(file *os.File) (fileIdentity, bool, error) {
	var info fileIDInfo
	err := windows.GetFileInformationByHandleEx(windows.Handle(file.Fd()), windows.FileIdInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err == nil && info.FileID != [16]byte{} {
		id, ok := windowsFileIdentity(info.VolumeSerialNumber, binary.LittleEndian.Uint64(info.FileID[8:]), binary.LittleEndian.Uint64(info.FileID[:8]))
		return id, ok, nil
	}
	var d windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &d); err != nil {
		return fileIdentity{}, false, &os.PathError{Op: "GetFileInformationByHandle", Path: file.Name(), Err: err}
	}
	id, ok := windowsFileIdentity(uint64(d.VolumeSerialNumber), 0, uint64(d.FileIndexHigh)<<32|uint64(d.FileIndexLow))
	return id, ok, nil
}

var procReOpenFile = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReOpenFile")

// chmodCreatedDirectory sets mode on dir, an open handle, when it is still
// the directory the extraction created. The mode is changed through a
// second handle to the same open file (ReOpenFile adds the attribute-write
// access the first lacks), whose identity is checked again, so a directory
// renamed and replaced by name in between is never changed. As with
// os.Chmod on Windows, a mode only sets or clears the read-only attribute.
func chmodCreatedDirectory(dir *os.File, created os.FileInfo, target string, mode os.FileMode) error {
	opened, err := dir.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", target, err)
	}
	if !opened.IsDir() || !os.SameFile(opened, created) {
		return createdDirectoryChanged(target, nil)
	}
	r, _, callErr := procReOpenFile.Call(
		dir.Fd(),
		uintptr(windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES),
		uintptr(windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE),
		uintptr(windows.FILE_FLAG_BACKUP_SEMANTICS),
	)
	if windows.Handle(r) == windows.InvalidHandle {
		return fmt.Errorf("chmod %s: %w", target, callErr)
	}
	attrs := os.NewFile(r, target)
	defer attrs.Close()
	reopened, err := attrs.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", target, err)
	}
	if !os.SameFile(reopened, created) {
		return createdDirectoryChanged(target, nil)
	}
	if err := attrs.Chmod(mode); err != nil {
		return fmt.Errorf("chmod %s: %w", target, err)
	}
	return nil
}
