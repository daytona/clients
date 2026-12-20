// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var archiveBeforeRegularOpen func(target string)

// archiveBeforeSourceOpen runs once the walk has listed a regular entry of a
// directory being archived and its identity is kept, just before the entry
// is opened (a test seam for an entry replaced in between).
var archiveBeforeSourceOpen func(current string)

// archiveAfterSourceOpen runs once a regular entry of a directory being
// archived is open and checked, just before it is read (a test seam for a
// file cut short in between).
var archiveAfterSourceOpen func(current string)

// archiveOpenSource opens a regular entry of a directory being archived; a
// test replaces it to inject open errors.
var archiveOpenSource = openArchiveRegular

// archiveAfterParentPinned runs once a regular entry's parent directory is
// open, just before the file is created in it (a test seam for swap races).
var archiveAfterParentPinned func(target string)

type archiveExtractor interface {
	Close() error
	// ExtractDirectory makes the directory relPath if it is missing. Its mode
	// is recorded for ApplyDirectoryModes only when this extraction made it.
	ExtractDirectory(relPath string, target string, mode os.FileMode) error
	// ApplyDirectoryModes sets the recorded modes, once every entry is
	// written, so a read-only or 0000 directory does not stop its children.
	ApplyDirectoryModes() error
	OpenRegular(relPath string, target string, mode os.FileMode) (*os.File, error)
	ExtractHardLink(header *tar.Header, relPath string, target string) error
	ExtractSymlink(header *tar.Header, relPath string, target string) error
}

// ArchiveFilter decides which entries of a directory archive are kept.
// rel is slash-separated and relative to the archived directory.
type ArchiveFilter interface {
	// Keep reports whether the entry is archived and, for a directory that is
	// not, whether the walk still looks inside it (something below it may be
	// kept; its directory entry is then written before the first kept child).
	// parent is the state Keep returned for the entry's directory (nil for an
	// entry at the top); state is handed to the directory's own entries. An
	// error ends the walk.
	Keep(rel string, isDir bool, parent any) (keep, descend bool, state any, err error)
}

// ArchiveDirectory streams dir as a tar archive with every entry.
func ArchiveDirectory(dir string) (io.ReadCloser, error) {
	return ArchiveDirectoryFiltered(dir, nil)
}

// ArchiveDirectoryFiltered streams dir as a tar archive with the entries
// filter keeps (every entry when filter is nil).
func ArchiveDirectoryFiltered(dir string, filter ArchiveFilter) (io.ReadCloser, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	source := newArchiveSource(root)
	pr, pw := io.Pipe()
	go func() {
		defer root.Close()
		tw := tar.NewWriter(pw)
		err := WalkArchiveEntries(dir, filter, func(rel, current string, info os.FileInfo) error {
			mode := info.Mode()
			if !mode.IsRegular() && !mode.IsDir() && mode&os.ModeSymlink == 0 {
				return fmt.Errorf("unsupported entry %s (only regular files, directories, and symlinks can be archived)", current)
			}
			link := ""
			if info.Mode()&os.ModeSymlink != 0 {
				// Archive the link itself (like tar does). Extraction refuses
				// absolute, volume-qualified and parent-relative (`..`)
				// targets, so fail here, at the source, with the offending
				// path — not on the other side with a half-extracted tree.
				var err error
				link, err = os.Readlink(current)
				if err != nil {
					return err
				}
				if unsafeLinkTarget(link) {
					return fmt.Errorf("cp -r: symlink %s -> %s cannot be copied (absolute, volume-qualified or parent-relative link target); replace it with a relative link inside the directory or exclude it", rel, link)
				}
			}
			header, err := tar.FileInfoHeader(info, link)
			if err != nil {
				return err
			}
			header.Name = rel
			if info.IsDir() {
				header.Name += "/"
			}
			if info.IsDir() || link != "" {
				return tw.WriteHeader(header)
			}
			file, size, err := source.open(rel, current, info)
			if err != nil {
				return err
			}
			header.Size = size
			err = tw.WriteHeader(header)
			if err == nil {
				// Exactly the opened size: a file cut short since is refused,
				// growth after the open is not read.
				if _, err = io.CopyN(tw, file, size); errors.Is(err, io.EOF) {
					err = archiveSourceChanged(current)
				}
			}
			closeErr := file.Close()
			if err == nil {
				err = closeErr
			}
			return err
		})
		// On an error, end the stream without the tar trailer, so a reader
		// that stops at the trailer still sees the error.
		if err == nil {
			err = tw.Close()
		}
		_ = pw.CloseWithError(err)
	}()
	return pr, nil
}

// archiveSource opens the regular entries of a directory being archived,
// relative to the directory (root).
type archiveSource struct {
	root *os.Root
	// escapes is the error root gives for a name that resolves outside it.
	escapes error
}

func newArchiveSource(root *os.Root) archiveSource {
	// os.Root does not export its "path escapes from parent" error: take it
	// from a name that always escapes.
	var escapes error
	if _, err := root.Lstat(".."); err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			escapes = pathErr.Err
		}
	}
	return archiveSource{root: root, escapes: escapes}
}

// open opens the regular entry rel, which the walk listed as info, for
// reading. Its identity (device and inode, or volume and file index) is
// kept from an lstat relative to the directory taken when the walk reports
// it (sameWalkedEntry ties it to info where info carries an identity), the
// entry is opened
// without blocking on a FIFO and without leaving the directory, and the
// opened file must be a regular file with that identity: an entry replaced,
// removed, or turned into a link or a FIFO since then is refused rather
// than read. size is the opened file's size, the bytes the archive carries.
func (s archiveSource) open(rel, current string, info os.FileInfo) (*os.File, int64, error) {
	name := filepath.FromSlash(rel)
	walked, err := s.root.Lstat(name)
	if err != nil {
		return nil, 0, s.openError(current, err)
	}
	if !walked.Mode().IsRegular() || !sameWalkedEntry(walked, info) {
		return nil, 0, archiveSourceChanged(current)
	}
	if archiveBeforeSourceOpen != nil {
		archiveBeforeSourceOpen(current)
	}
	file, err := archiveOpenSource(s.root, name)
	if err != nil {
		return nil, 0, s.openError(current, err)
	}
	opened, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, err
	}
	same := false
	if opened.Mode().IsRegular() {
		if same, err = sameOpenedFile(file, opened, walked); err != nil {
			_ = file.Close()
			return nil, 0, err
		}
	}
	if !same {
		_ = file.Close()
		return nil, 0, archiveSourceChanged(current)
	}
	if archiveAfterSourceOpen != nil {
		archiveAfterSourceOpen(current)
	}
	return file, opened.Size(), nil
}

// sameUnidentifiedFile is the check of an opened file on a volume that
// reports no file identity (a zero file index): the opened file has the
// size and modification time of the entry the walk listed.
func sameUnidentifiedFile(opened, walked os.FileInfo) bool {
	return opened.Size() == walked.Size() && opened.ModTime().Equal(walked.ModTime())
}

// openError is the error of a failed lstat or open of current: the changed
// error when the failure says the entry is no longer the file the walk
// listed, else the failure itself.
func (s archiveSource) openError(current string, err error) error {
	if archiveEntryReplaced(err) || (s.escapes != nil && errors.Is(err, s.escapes)) {
		return errors.Join(archiveSourceChanged(current), err)
	}
	return err
}

// archiveSourceChanged is the error of an entry that is no longer the file
// the walk listed.
func archiveSourceChanged(current string) error {
	return fmt.Errorf("%s changed while the directory was being archived; keep the directory unchanged until the command finishes", current)
}

// WalkArchiveEntries calls fn, in archive order, for every entry of dir the
// filter keeps (all of them when filter is nil): rel is the slash-separated
// archive name, current the local path. A directory that is not kept but
// holds kept entries is reported just before the first of them, so the
// archive never names a child without its parent. A directory that is not
// kept and that the filter does not descend into is never read, and a
// permission error on a directory that is not kept is ignored. When dir
// itself is a symbolic link, the walk lists the directory it points to (as
// for `dir/`); links inside the directory are reported as links.
func WalkArchiveEntries(dir string, filter ArchiveFilter, fn func(rel, current string, info os.FileInfo) error) error {
	type openDir struct {
		rel, current string
		entry        fs.DirEntry
		state        any
		kept         bool
		reported     bool
	}
	var open []openDir // the directories on the path to the current entry
	// WalkDir reports a root that is a link (or a Windows junction) as one
	// entry and never reads the directory behind it; with a trailing
	// separator the root resolves to that directory.
	walkRoot := dir
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() && !os.IsPathSeparator(dir[len(dir)-1]) {
		walkRoot += string(filepath.Separator)
	}
	return filepath.WalkDir(walkRoot, func(current string, entry fs.DirEntry, walkErr error) error {
		rel, err := filepath.Rel(dir, current)
		if err != nil {
			return err
		}
		if rel == "." {
			return walkErr
		}
		rel = filepath.ToSlash(rel)
		// Drop the directories the walk has left.
		for len(open) > 0 {
			top := open[len(open)-1].rel
			if top == rel || strings.HasPrefix(rel, top+"/") {
				break
			}
			open = open[:len(open)-1]
		}
		if walkErr != nil {
			// A directory that could not be read (it was reported first).
			if len(open) > 0 && open[len(open)-1].rel == rel && !open[len(open)-1].kept && errors.Is(walkErr, fs.ErrPermission) {
				return nil
			}
			return walkErr
		}
		var parent any
		if len(open) > 0 {
			parent = open[len(open)-1].state
		}
		keep, descend, state := true, true, any(nil)
		if filter != nil {
			if keep, descend, state, err = filter.Keep(rel, entry.IsDir(), parent); err != nil {
				return err
			}
		}
		if entry.IsDir() {
			if !keep && !descend {
				return filepath.SkipDir
			}
			open = append(open, openDir{rel: rel, current: current, entry: entry, state: state, kept: keep})
		}
		if !keep {
			return nil
		}
		last := len(open)
		if entry.IsDir() {
			last-- // the entry itself is reported below
		}
		for i := 0; i < last; i++ {
			if open[i].reported {
				continue
			}
			info, err := open[i].entry.Info()
			if err != nil {
				return err
			}
			if err := fn(open[i].rel, open[i].current, info); err != nil {
				return err
			}
			open[i].reported = true
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			open[len(open)-1].reported = true
		}
		return fn(rel, current, info)
	})
}

// archivePermissions is the permission bits of an entry's mode field. The
// field is not an os.FileMode: values such as 1<<23 land on Go's setuid,
// setgid and sticky bits, which Chmod applies.
func archivePermissions(header *tar.Header) os.FileMode {
	return os.FileMode(header.Mode).Perm()
}

func ExtractArchive(r io.Reader, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}
	extractor, err := newArchiveExtractor(dst)
	if err != nil {
		return err
	}
	defer extractor.Close()
	if err := extractEntries(r, dst, extractor); err != nil {
		// What was extracted keeps its recorded modes; the entry's error is
		// the one reported.
		_ = extractor.ApplyDirectoryModes()
		return err
	}
	return extractor.ApplyDirectoryModes()
}

func extractEntries(r io.Reader, dst string, extractor archiveExtractor) error {
	root, err := filepath.Abs(dst)
	if err != nil {
		return fmt.Errorf("resolve destination %s: %w", dst, err)
	}
	root = filepath.Clean(root)
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar stream: %w", err)
		}
		// The zip-slip barrier CodeQL (go/zipslip) recognises: any ".." in
		// the entry name is refused outright — including inside a component
		// such as `report..json`, a name we accept losing rather than carry
		// a static-analysis exception; `resolveArchiveTarget` re-checks
		// containment on the cleaned absolute target below.
		if strings.Contains(header.Name, "..") {
			return fmt.Errorf("tar entry escapes destination ('..' in name): %s", header.Name)
		}
		entry, err := resolveArchiveTarget(dst, header.Name)
		if err != nil {
			return err
		}
		if entry.target != root && !strings.HasPrefix(entry.target, dirPrefix(root)) {
			return fmt.Errorf("tar entry escapes destination: %s", header.Name)
		}
		// A root-mapped entry (".", "/", "") may not restyle the caller's
		// directory: skip its mode, keep extracting its children.
		if entry.relPath == "." || entry.relPath == "" {
			if header.Typeflag == tar.TypeDir {
				continue
			}
			return fmt.Errorf("tar entry %q maps to the destination root", header.Name)
		}
		switch header.Typeflag {
		case tar.TypeLink:
			if err := extractor.ExtractHardLink(header, entry.relPath, entry.target); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := extractor.ExtractSymlink(header, entry.relPath, entry.target); err != nil {
				return err
			}
		case tar.TypeDir:
			if err := extractor.ExtractDirectory(entry.relPath, entry.target, archivePermissions(header)); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if archiveBeforeRegularOpen != nil {
				archiveBeforeRegularOpen(entry.target)
			}
			mode := archivePermissions(header)
			file, err := extractor.OpenRegular(entry.relPath, entry.target, mode)
			if err != nil {
				return fmt.Errorf("create %s: %w", entry.target, err)
			}
			if _, err := io.Copy(file, tr); err != nil {
				_ = file.Close()
				return fmt.Errorf("write %s: %w", entry.target, err)
			}
			if err := file.Chmod(mode); err != nil {
				_ = file.Close()
				return fmt.Errorf("chmod %s: %w", entry.target, err)
			}
			if err := file.Close(); err != nil {
				return fmt.Errorf("close %s: %w", entry.target, err)
			}
		default:
			return fmt.Errorf("unsupported tar entry %s (%d)", header.Name, header.Typeflag)
		}
	}
}

// createdDirectories tracks the directories an extraction made and the modes
// their entries recorded. A directory that existed before the extraction is
// never in it, so its mode is left as it is.
type createdDirectories struct {
	// made holds each directory the extraction made, by slash-separated
	// path relative to the destination, with its identity when made.
	made  map[string]os.FileInfo
	modes map[string]pendingDirectoryMode
}

type pendingDirectoryMode struct {
	relPath string
	target  string
	mode    os.FileMode
}

func newCreatedDirectories() createdDirectories {
	return createdDirectories{made: map[string]os.FileInfo{}, modes: map[string]pendingDirectoryMode{}}
}

func (c createdDirectories) created(parts []string, info os.FileInfo) {
	c.made[strings.Join(parts, "/")] = info
}

// record keeps mode for relPath when the extraction made that directory; the
// last entry for a directory wins.
func (c createdDirectories) record(relPath string, target string, mode os.FileMode) {
	key := strings.Join(splitArchiveRel(relPath), "/")
	if _, ok := c.made[key]; ok {
		c.modes[key] = pendingDirectoryMode{relPath: relPath, target: target, mode: mode}
	}
}

// apply calls set for every recorded mode, deepest directory first, so a
// parent's mode never blocks reaching its children. Every directory is
// tried; the errors are joined.
func (c createdDirectories) apply(set func(relPath string, target string, created os.FileInfo, mode os.FileMode) error) error {
	keys := make([]string, 0, len(c.modes))
	for key := range c.modes {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		di, dj := strings.Count(keys[i], "/"), strings.Count(keys[j], "/")
		if di != dj {
			return di > dj
		}
		return keys[i] < keys[j]
	})
	var errs []error
	for _, key := range keys {
		pending := c.modes[key]
		if err := set(pending.relPath, pending.target, c.made[key], pending.mode); err != nil {
			errs = append(errs, err)
		}
		delete(c.modes, key)
	}
	return errors.Join(errs...)
}

// createdDirectoryChanged is the error of a directory the extraction made
// that is no longer there, or no longer the same directory, when its mode
// is set.
func createdDirectoryChanged(target string, cause error) error {
	err := fmt.Errorf("%s changed while the archive was extracted; its mode was not set", target)
	if cause != nil {
		return errors.Join(err, cause)
	}
	return err
}
