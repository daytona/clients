// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package toolbox

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func openRegularAt(parent *os.File, base string, target string, mode os.FileMode) (*os.File, error) {
	err := requireRegularTarget(parent, base, target)
	switch {
	case err == nil:
		if err := unix.Unlinkat(int(parent.Fd()), base, 0); err != nil {
			return nil, err
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, err
	}
	fd, err := unix.Openat(int(parent.Fd()), base, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("refusing to write through symlink %s", target)
		}
		return nil, err
	}
	file := os.NewFile(uintptr(fd), target)
	if file == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("wrap %s handle: %w", target, unix.EINVAL)
	}
	return file, nil
}

func requireRegularAt(parent *os.File, base string, target string) error {
	return requireRegularTarget(parent, base, target)
}

func requireRegularTarget(parent *os.File, base string, target string) error {
	var stat unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), base, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return os.ErrNotExist
		}
		return err
	}
	if stat.Mode&unix.S_IFMT == unix.S_IFLNK {
		return fmt.Errorf("refusing to write through symlink %s", target)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("%s exists and is not a regular file", target)
	}
	return nil
}

func duplicateDir(dir *os.File) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), dir.Name())
	if file == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("wrap %s handle: %w", dir.Name(), unix.EINVAL)
	}
	return file, nil
}

// openDirectoryAt opens the directory name inside parent, refusing a link.
// With create, a missing directory is made; created reports whether this
// call made it.
func openDirectoryAt(parent *os.File, name string, target string, create bool) (*os.File, bool, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == nil {
		file := os.NewFile(uintptr(fd), target)
		if file == nil {
			_ = unix.Close(fd)
			return nil, false, fmt.Errorf("wrap %s handle: %w", target, unix.EINVAL)
		}
		return file, false, nil
	}
	var stat unix.Stat_t
	statErr := unix.Fstatat(int(parent.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if statErr == nil {
		if stat.Mode&unix.S_IFMT == unix.S_IFLNK {
			return nil, false, fmt.Errorf("refusing to extract through symlink %s", target)
		}
		if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
			return nil, false, fmt.Errorf("%s exists and is not a directory", target)
		}
		return nil, false, err
	}
	if !errors.Is(statErr, unix.ENOENT) {
		return nil, false, statErr
	}
	if !create {
		return nil, false, os.ErrNotExist
	}
	created := true
	if mkErr := unix.Mkdirat(int(parent.Fd()), name, 0o755); mkErr != nil {
		if !errors.Is(mkErr, unix.EEXIST) {
			return nil, false, fmt.Errorf("create %s: %w", target, mkErr)
		}
		created = false
	}
	fd, err = unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, false, fmt.Errorf("refusing to extract through symlink %s", target)
		}
		return nil, false, fmt.Errorf("open %s: %w", target, err)
	}
	file := os.NewFile(uintptr(fd), target)
	if file == nil {
		_ = unix.Close(fd)
		return nil, false, fmt.Errorf("wrap %s handle: %w", target, unix.EINVAL)
	}
	return file, created, nil
}

func unlinkIfExists(parent *os.File, base string) error {
	err := unix.Unlinkat(int(parent.Fd()), base, 0)
	if err == nil || errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

// copyHardLinkTargetAt writes a copy of the hard link source where the link
// could not be made. The source is checked on the open descriptor: it must
// be a regular file this extraction wrote. The copy is recorded as written.
func copyHardLinkTargetAt(sourceParent *os.File, sourceBase string, destParent *os.File, destBase string, source string, target string, mode os.FileMode, header *tar.Header, written extractedFiles) error {
	sourceFD, err := unix.Openat(int(sourceParent.Fd()), sourceBase, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", source, err)
	}
	input := os.NewFile(uintptr(sourceFD), source)
	if input == nil {
		_ = unix.Close(sourceFD)
		return fmt.Errorf("wrap %s handle: %w", source, unix.EINVAL)
	}
	defer input.Close()
	// Re-check on the OPEN descriptor: the earlier Lstat can be raced by a
	// swap to a FIFO or device, which would block or misbehave under copy.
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
	output, err := openRegularAt(destParent, destBase, target, mode)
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

// identityAt is the identity of name inside parent, not following a link;
// false when the file system reports no inode number.
func identityAt(parent *os.File, name string) (fileIdentity, bool, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fileIdentity{}, false, err
	}
	id, ok := knownFileIdentity(uint64(stat.Dev), 0, uint64(stat.Ino))
	return id, ok, nil
}

// openedFileIdentity is the identity of an open file; false when the file
// system reports no inode number.
func openedFileIdentity(file *os.File) (fileIdentity, bool, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return fileIdentity{}, false, err
	}
	id, ok := knownFileIdentity(uint64(stat.Dev), 0, uint64(stat.Ino))
	return id, ok, nil
}
