// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package toolbox

import (
	"archive/tar"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

type unixArchiveExtractor struct {
	rootPath string
	root     *os.File
	dirs     createdDirectories
	written  extractedFiles
}

func newArchiveExtractor(dst string) (archiveExtractor, error) {
	rootPath, err := filepath.Abs(dst)
	if err != nil {
		return nil, fmt.Errorf("resolve destination %s: %w", dst, err)
	}
	// Pin the destination before resolving names. Never reopen a resolved path:
	// a concurrent rename or symlink swap must not redirect descriptor writes.
	fd, err := unix.Open(rootPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", rootPath, err)
	}
	root := os.NewFile(uintptr(fd), rootPath)
	// Keep parent paths and containment checks in the same canonical space.
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("resolve destination %s: %w", dst, err)
	}
	opened, err := root.Stat()
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("stat destination %s: %w", dst, err)
	}
	resolved, err := os.Stat(rootPath)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("stat destination %s: %w", dst, err)
	}
	if !os.SameFile(opened, resolved) {
		_ = root.Close()
		return nil, fmt.Errorf("destination %s changed while opening the archive root", dst)
	}
	return &unixArchiveExtractor{rootPath: rootPath, root: root, dirs: newCreatedDirectories(), written: extractedFiles{}}, nil
}

func (e *unixArchiveExtractor) Close() error {
	return e.root.Close()
}

func (e *unixArchiveExtractor) ExtractDirectory(relPath string, target string, mode os.FileMode) error {
	dir, err := e.ensureDir(relPath)
	if err != nil {
		return err
	}
	_ = dir.Close()
	e.dirs.record(relPath, target, mode)
	return nil
}

func (e *unixArchiveExtractor) ApplyDirectoryModes() error {
	return e.dirs.apply(func(relPath string, target string, created os.FileInfo, mode os.FileMode) error {
		parts := splitArchiveRel(relPath)
		dir, err := duplicateDir(e.root)
		if err != nil {
			return err
		}
		currentPath := e.rootPath
		for _, part := range parts {
			currentPath = filepath.Join(currentPath, part)
			next, _, err := openDirectoryAt(dir, part, currentPath, false)
			_ = dir.Close()
			if err != nil {
				return createdDirectoryChanged(target, err)
			}
			dir = next
		}
		defer dir.Close()
		opened, err := dir.Stat()
		if err != nil {
			return fmt.Errorf("stat %s: %w", target, err)
		}
		if !os.SameFile(opened, created) {
			return createdDirectoryChanged(target, nil)
		}
		if err := dir.Chmod(mode); err != nil {
			return fmt.Errorf("chmod %s: %w", target, err)
		}
		return nil
	})
}

func (e *unixArchiveExtractor) OpenRegular(relPath string, target string, mode os.FileMode) (*os.File, error) {
	parent, base, _, err := e.openParent(relPath, true)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	if archiveAfterParentPinned != nil {
		archiveAfterParentPinned(target)
	}
	file, err := openRegularAt(parent, base, target, mode)
	if err != nil {
		return nil, err
	}
	if err := e.written.add(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func (e *unixArchiveExtractor) ExtractHardLink(header *tar.Header, relPath string, target string) error {
	if unsafeLinkTarget(header.Linkname) {
		return fmt.Errorf("tar hard link %s -> %s: absolute or parent-relative link targets are refused", header.Name, header.Linkname)
	}
	source, err := resolveArchiveTarget(e.rootPath, header.Linkname)
	if err != nil {
		return fmt.Errorf("tar hard link %s -> %s: %w", header.Name, header.Linkname, err)
	}
	sourceParent, sourceBase, _, err := e.openParent(source.relPath, false)
	if err != nil {
		return fmt.Errorf("tar hard link %s -> %s: %w", header.Name, header.Linkname, err)
	}
	defer sourceParent.Close()
	if err := requireRegularAt(sourceParent, sourceBase, source.target); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("tar hard link %s -> %s: target has not been extracted yet", header.Name, header.Linkname)
		}
		return fmt.Errorf("tar hard link %s -> %s: %w", header.Name, header.Linkname, err)
	}
	sourceID, known, err := identityAt(sourceParent, sourceBase)
	if err != nil {
		return fmt.Errorf("tar hard link %s -> %s: %w", header.Name, header.Linkname, err)
	}
	if !e.written.has(sourceID, known) {
		return hardLinkSourceNotExtracted(header)
	}
	destParent, destBase, _, err := e.openParent(relPath, true)
	if err != nil {
		return err
	}
	defer destParent.Close()
	if err := unlinkIfExists(destParent, destBase); err != nil {
		return err
	}
	if archiveBeforeHardLink != nil {
		archiveBeforeHardLink(source.target)
	}
	if !archiveCopyHardLinks {
		if err := unix.Linkat(int(sourceParent.Fd()), sourceBase, int(destParent.Fd()), destBase, 0); err == nil {
			// The source name may have changed since it was checked: the
			// new name must still be a file this extraction wrote.
			linked, known, statErr := identityAt(destParent, destBase)
			if statErr == nil && e.written.has(linked, known) {
				return nil
			}
			_ = unix.Unlinkat(int(destParent.Fd()), destBase, 0)
			if statErr != nil {
				return fmt.Errorf("stat %s: %w", target, statErr)
			}
			return hardLinkSourceNotExtracted(header)
		}
	}
	return copyHardLinkTargetAt(sourceParent, sourceBase, destParent, destBase, source.target, target, archivePermissions(header), header, e.written)
}

func (e *unixArchiveExtractor) ExtractSymlink(header *tar.Header, relPath string, target string) error {
	if unsafeLinkTarget(header.Linkname) {
		return fmt.Errorf("tar symlink %s -> %s: absolute or parent-relative link targets are refused", header.Name, header.Linkname)
	}
	parent, base, parentPath, err := e.openParent(relPath, true)
	if err != nil {
		return err
	}
	defer parent.Close()
	if !within(e.rootPath, parentPath) {
		return fmt.Errorf("tar symlink %s: parent escapes destination", header.Name)
	}
	dest := filepath.Clean(filepath.Join(parentPath, header.Linkname))
	resolvedDest, err := evalSymlinksLenient(dest)
	if err != nil {
		return fmt.Errorf("tar symlink %s -> %s: %w", header.Name, header.Linkname, err)
	}
	if !within(e.rootPath, resolvedDest) {
		return fmt.Errorf("tar symlink %s -> %s escapes destination", header.Name, header.Linkname)
	}
	safeLink, err := filepath.Rel(parentPath, resolvedDest)
	if err != nil {
		return fmt.Errorf("tar symlink %s: %w", header.Name, err)
	}
	if err := unlinkIfExists(parent, base); err != nil {
		return err
	}
	if err := unix.Symlinkat(safeLink, int(parent.Fd()), base); err != nil {
		return fmt.Errorf("create symlink %s: %w", target, err)
	}
	return nil
}

func (e *unixArchiveExtractor) ensureDir(relPath string) (*os.File, error) {
	current, err := duplicateDir(e.root)
	if err != nil {
		return nil, err
	}
	currentPath := e.rootPath
	parts := splitArchiveRel(relPath)
	for i, part := range parts {
		currentPath = filepath.Join(currentPath, part)
		next, err := e.openOrCreateDir(current, parts[:i+1], currentPath, true)
		if err != nil {
			_ = current.Close()
			return nil, err
		}
		_ = current.Close()
		current = next
	}
	return current, nil
}

// openOrCreateDir opens the last of parts inside parent (with create, making
// it), and records a directory it makes as created by this extraction.
func (e *unixArchiveExtractor) openOrCreateDir(parent *os.File, parts []string, target string, create bool) (*os.File, error) {
	dir, created, err := openDirectoryAt(parent, parts[len(parts)-1], target, create)
	if err != nil || !created {
		return dir, err
	}
	info, err := dir.Stat()
	if err != nil {
		_ = dir.Close()
		return nil, fmt.Errorf("stat %s: %w", target, err)
	}
	e.dirs.created(parts, info)
	return dir, nil
}

func (e *unixArchiveExtractor) openParent(relPath string, create bool) (*os.File, string, string, error) {
	parts := splitArchiveRel(relPath)
	if len(parts) == 0 {
		root, err := duplicateDir(e.root)
		return root, ".", e.rootPath, err
	}
	current, err := duplicateDir(e.root)
	if err != nil {
		return nil, "", "", err
	}
	currentPath := e.rootPath
	for i, part := range parts[:len(parts)-1] {
		currentPath = filepath.Join(currentPath, part)
		next, openErr := e.openOrCreateDir(current, parts[:i+1], currentPath, create)
		if openErr != nil {
			_ = current.Close()
			return nil, "", "", openErr
		}
		_ = current.Close()
		current = next
	}
	return current, parts[len(parts)-1], currentPath, nil
}
