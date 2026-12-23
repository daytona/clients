// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"crypto/md5"
	stderrors "errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daytona/clients/sdk-go/pkg/errors"
)

// Filtering of Docker build contexts with .dockerignore rules.
//
// Matching follows Docker's own rules (moby/patternmatcher and the BuildKit context walker), not
// .gitignore rules: every pattern is anchored at the context root, "*" and "?" never cross a "/",
// "**" spans any number of directories, a later "!" rule re-includes what an earlier rule
// excluded, and a rule that matches a directory excludes everything below it. A pattern Docker
// rejects fails the upload instead of being skipped.

// dockerignoreLiteralChars are the regexp metacharacters Docker escapes so that they match
// literally. Its escape table is meant to cover "{", "|" and "}" too but overflows for them, so
// those reach the regexp unescaped.
const dockerignoreLiteralChars = ".+()$"

// dockerignoreWildcardChars make a pattern more than a plain path prefix.
const dockerignoreWildcardChars = "*[]?^\\"

type dockerignoreMatchType int

const (
	dockerignoreExact dockerignoreMatchType = iota
	dockerignorePrefix
	dockerignoreSuffix
	dockerignoreRegexp
)

type dockerignorePattern struct {
	cleaned   string
	exclusion bool
	matchType dockerignoreMatchType
	regexp    *regexp.Regexp
}

func (p *dockerignorePattern) match(relative string) bool {
	switch p.matchType {
	case dockerignoreExact:
		return relative == p.cleaned
	case dockerignorePrefix:
		return strings.HasPrefix(relative, p.cleaned[:len(p.cleaned)-2])
	case dockerignoreSuffix:
		suffix := p.cleaned[2:]
		return strings.HasSuffix(relative, suffix) || (strings.HasPrefix(suffix, "/") && relative == suffix[1:])
	default:
		return p.regexp.MatchString(relative)
	}
}

func (p *dockerignorePattern) withoutTrailingGlob() string {
	return strings.TrimSuffix(strings.TrimSuffix(p.cleaned, "/**"), "/*")
}

// compileDockerignorePattern turns one cleaned pattern into a matcher the way
// moby/patternmatcher does, but eagerly, so that a pattern Docker rejects is reported up front.
func compileDockerignorePattern(cleaned string, exclusion bool) (*dockerignorePattern, error) {
	if _, err := filepath.Match(cleaned, "."); err != nil {
		return nil, err
	}

	var regex strings.Builder
	regex.WriteString("^")
	matchType := dockerignoreExact
	runes := []rune(cleaned)
	for i, position := 0, 0; position < len(runes); i++ {
		char := runes[position]
		position++
		switch {
		case char == '*':
			if position < len(runes) && runes[position] == '*' {
				position++
				// "**/" behaves like "**".
				if position < len(runes) && runes[position] == '/' {
					position++
				}
				if position == len(runes) {
					if matchType == dockerignoreExact {
						matchType = dockerignorePrefix
					} else {
						regex.WriteString(".*")
						matchType = dockerignoreRegexp
					}
				} else {
					regex.WriteString("(.*/)?")
					matchType = dockerignoreRegexp
				}
				if i == 0 {
					matchType = dockerignoreSuffix
				}
			} else {
				regex.WriteString("[^/]*")
				matchType = dockerignoreRegexp
			}
		case char == '?':
			regex.WriteString("[^/]")
			matchType = dockerignoreRegexp
		case strings.ContainsRune(dockerignoreLiteralChars, char):
			regex.WriteString(`\` + string(char))
		case char == '\\':
			if position < len(runes) {
				regex.WriteString(`\` + string(runes[position]))
				position++
				matchType = dockerignoreRegexp
			} else {
				regex.WriteString(`\`)
			}
		case char == '[' || char == ']':
			regex.WriteRune(char)
			matchType = dockerignoreRegexp
		default:
			regex.WriteRune(char)
		}
	}

	pattern := &dockerignorePattern{cleaned: cleaned, exclusion: exclusion, matchType: matchType}
	if matchType == dockerignoreRegexp {
		compiled, err := regexp.Compile(regex.String() + "$")
		if err != nil {
			return nil, err
		}
		pattern.regexp = compiled
	}
	return pattern, nil
}

// parseDockerignore reads .dockerignore content into patterns, in file order, the way Docker's
// ignorefile.ReadAll and patternmatcher.New do.
func parseDockerignore(content, source string) ([]*dockerignorePattern, error) {
	var patterns []*dockerignorePattern
	for lineNumber, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if lineNumber == 0 {
			line = strings.TrimPrefix(line, "\ufeff")
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if os.PathSeparator == '\\' {
			// On Windows a backslash is a path separator, never an escape.
			line = strings.ReplaceAll(line, `\`, "/")
		}
		exclusion := strings.HasPrefix(line, "!")
		if exclusion {
			line = strings.TrimSpace(line[1:])
		}
		if line != "" {
			line = path.Clean(line)
			// A leading slash is redundant: every pattern is relative to the context root.
			if len(line) > 1 && line[0] == '/' {
				line = line[1:]
			}
		}
		if exclusion {
			line = "!" + line
		}

		pattern, err := newDockerignorePattern(line)
		if pattern == nil && err == nil {
			continue
		}
		if err != nil {
			message := fmt.Sprintf("%s:%d: invalid pattern %q: %v", source, lineNumber+1, strings.TrimSpace(rawLine), err)
			return nil, errors.WrapDaytonaError(err, message, 0, nil)
		}
		patterns = append(patterns, pattern)
	}
	return patterns, nil
}

// newDockerignorePattern reads one pattern of the ignore file the way Docker's matcher does. It
// cleans the pattern again, "!" included, and reads the "!" anew, so "!/" becomes the illegal "!"
// and "/!a" re-includes "a". It returns nil for a pattern that is left empty.
func newDockerignorePattern(line string) (*dockerignorePattern, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil, nil
	}
	line = path.Clean(line)
	exclusion := line[0] == '!'
	if exclusion {
		if len(line) == 1 {
			return nil, stderrors.New(`illegal exclusion pattern: "!"`)
		}
		line = line[1:]
	}
	return compileDockerignorePattern(line, exclusion)
}

// dockerIgnore holds the .dockerignore rules of one build context.
type dockerIgnore struct {
	contextRoot          string
	realContextRoot      string
	patterns             []*dockerignorePattern
	hasExclusions        bool
	onlyPrefixExclusions bool
}

// loadDockerignore reads the rules at dockerignorePath. It returns nil when there is no such
// file or it has no rules, so that callers keep the unfiltered behaviour for contexts without a
// .dockerignore. A pattern Docker rejects is an error.
func loadDockerignore(dockerignorePath string) (*dockerIgnore, error) {
	if dockerignorePath == "" {
		return nil, nil
	}
	info, err := os.Stat(dockerignorePath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	content, err := os.ReadFile(dockerignorePath)
	if err != nil {
		return nil, errors.WrapDaytonaError(err, fmt.Sprintf("Failed to read %s: %v", dockerignorePath, err), 0, nil)
	}
	patterns, err := parseDockerignore(string(content), dockerignorePath)
	if err != nil {
		return nil, err
	}
	if len(patterns) == 0 {
		return nil, nil
	}
	absolute, err := filepath.Abs(dockerignorePath)
	if err != nil {
		return nil, errors.WrapDaytonaError(err, fmt.Sprintf("Failed to get absolute path: %v", err), 0, nil)
	}

	contextRoot := filepath.Dir(absolute)
	realContextRoot, err := realPath(contextRoot)
	if err != nil {
		realContextRoot = contextRoot
	}

	ignore := &dockerIgnore{
		contextRoot: contextRoot, realContextRoot: realContextRoot, patterns: patterns, onlyPrefixExclusions: true,
	}
	for _, pattern := range patterns {
		if !pattern.exclusion {
			continue
		}
		ignore.hasExclusions = true
		if strings.ContainsAny(pattern.withoutTrailingGlob(), dockerignoreWildcardChars) {
			ignore.onlyPrefixExclusions = false
		}
	}
	return ignore, nil
}

// relative returns localPath relative to the context root with "/" separators, or false when it
// lies outside the context.
//
// Links in the parent directories of localPath are resolved first and the result is taken against
// the resolved context root, so a path that reaches a file through a linked directory gets the name
// the file has in the context. The last element is not resolved: a link is named by itself.
func (d *dockerIgnore) relative(localPath string) (string, bool) {
	absolute, err := filepath.Abs(localPath)
	if err != nil {
		return "", false
	}
	if absolute == d.contextRoot {
		return ".", true
	}
	parent := filepath.Dir(absolute)
	if realParent, err := realPath(parent); err == nil {
		parent = realParent
	}
	return relativeTo(filepath.Join(parent, filepath.Base(absolute)), d.realContextRoot)
}

// relatives returns every name localPath has in the context: the one relative returns and the one
// it is written with. A source is left out when the rules exclude either name, since Docker sends
// it under neither. It is empty when localPath lies outside the context.
func (d *dockerIgnore) relatives(localPath string) []string {
	var names []string
	if resolved, inside := d.relative(localPath); inside {
		names = append(names, resolved)
	}
	if absolute, err := filepath.Abs(localPath); err == nil {
		if written, inside := relativeTo(absolute, d.contextRoot); inside && (len(names) == 0 || names[0] != written) {
			names = append(names, written)
		}
	}
	return names
}

func relativeTo(absolute, root string) (string, bool) {
	relative, err := filepath.Rel(root, absolute)
	if err != nil || relative == ".." || strings.HasPrefix(filepath.ToSlash(relative), "../") {
		// On a case-insensitive filesystem the two can name the same directory in different
		// cases, for example through a link whose target spells the context in another case.
		var found bool
		if relative, found = relativeBySameFile(absolute, root); !found {
			return "", false
		}
	}
	return onDiskRelative(root, filepath.ToSlash(relative)), true
}

// relativeBySameFile finds root among absolute and its parent directories by file identity, and
// returns absolute relative to it. absolute itself is not followed if it is a link.
func relativeBySameFile(absolute, root string) (string, bool) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return "", false
	}
	if info, err := os.Lstat(absolute); err == nil && os.SameFile(info, rootInfo) {
		return ".", true
	}
	for dir := filepath.Dir(absolute); ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, rootInfo) {
			relative, err := filepath.Rel(dir, absolute)
			return relative, err == nil
		}
		if filepath.Dir(dir) == dir {
			return "", false
		}
	}
}

// onDiskRelative spells each element of a path relative to root as its directory lists it. On a
// case-insensitive filesystem a path written in another case opens the same file, and the rules
// must see the name Docker's walk would. An element that does not exist is left as written.
func onDiskRelative(root, relative string) string {
	if relative == "." {
		return relative
	}
	parts := strings.Split(relative, "/")
	current := root
	for i, part := range parts {
		parts[i] = listedName(current, part)
		current = filepath.Join(current, parts[i])
	}
	return strings.Join(parts, "/")
}

// listedName returns the name dir lists for its entry name: name itself when it is listed, else
// the listed entry that is the same file (another case, a Windows short name or another Unicode
// form), else name. Links are compared, not followed.
func listedName(dir, name string) string {
	info, err := os.Lstat(filepath.Join(dir, name))
	if err != nil || !mayBeAlias(dir, name, info) {
		return name
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return name
	}
	for _, entry := range entries {
		if entry.Name() == name {
			return name
		}
	}
	for _, sameCase := range []bool{true, false} {
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), name) != sameCase {
				continue
			}
			if other, err := os.Lstat(filepath.Join(dir, entry.Name())); err == nil && os.SameFile(info, other) {
				return entry.Name()
			}
		}
	}
	return name
}

// mayBeAlias reports whether name may open an entry dir lists under another name. That needs a
// case-insensitive filesystem, a Windows short name (which holds a "~") or a non-ASCII name; an
// ASCII name whose other case is not the same entry is the listed name.
func mayBeAlias(dir, name string, info os.FileInfo) bool {
	if runtime.GOOS == "windows" && (strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ")) {
		// Windows drops a trailing dot or space when it opens a name.
		return true
	}
	for _, r := range name {
		if r >= utf8.RuneSelf || r == '~' {
			return true
		}
	}
	swapped := strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, name)
	if swapped == name {
		return false
	}
	other, err := os.Lstat(filepath.Join(dir, swapped))
	return err == nil && os.SameFile(info, other)
}

// match matches a context-relative path the way BuildKit does while it walks the context.
//
// parent holds, per pattern, whether it matched the parent directory (nil for an entry at the
// context root). It returns whether the path is excluded and the per-pattern results to pass on
// to its children. A pattern that matched a parent applies to every entry below it, and one
// skipped at the parent is checked against the entry itself only.
func (d *dockerIgnore) match(relative string, parent []bool) (bool, []bool) {
	excluded := false
	results := make([]bool, len(d.patterns))
	for i, pattern := range d.patterns {
		matched := parent != nil && parent[i]
		if !matched {
			// An exclusion can only change an excluded path, an inclusion an included one.
			if pattern.exclusion != excluded {
				continue
			}
			matched = pattern.match(relative)
		}
		results[i] = matched
		if matched {
			excluded = !pattern.exclusion
		}
	}
	return excluded, results
}

// excludes reports whether a context-relative path is excluded, given the directories above it.
func (d *dockerIgnore) excludes(relative string) bool {
	if relative == "." {
		// Docker never excludes the context root itself.
		return false
	}
	parts := strings.Split(relative, "/")
	var parent []bool
	for depth := 1; depth < len(parts); depth++ {
		_, parent = d.match(strings.Join(parts[:depth], "/"), parent)
	}
	excluded, _ := d.match(relative, parent)
	return excluded
}

// mayIncludeBelow reports whether a later "!" rule could re-include something inside an excluded
// directory.
func (d *dockerIgnore) mayIncludeBelow(relativeDir string) bool {
	if !d.hasExclusions {
		return false
	}
	if !d.onlyPrefixExclusions {
		return true
	}
	dirSlash := relativeDir + "/"
	for _, pattern := range d.patterns {
		if pattern.exclusion && strings.HasPrefix(pattern.withoutTrailingGlob()+"/", dirSlash) {
			return true
		}
	}
	return false
}

// contextEntry is one entry of a build context source that the rules keep.
type contextEntry struct {
	localPath   string
	archivePath string
	info        os.FileInfo
}

// pendingContextDir is an excluded directory that is archived only if something below it is
// re-included.
type pendingContextDir struct {
	entry   contextEntry
	emitted bool
}

// contextView is the context-relative name of an entry and, per pattern, whether it matched the
// entry's parent directory (nil at the context root).
type contextView struct {
	relative string
	parent   []bool
}

// contextEntries lists every entry of a source that the rules keep, parents before children and
// siblings in name order, as the unfiltered archive lists them. Symlinks are kept as links and
// never followed, and a source outside the context root is not filtered at all. A source reached
// through a linked directory is matched by the name of what it reaches as well as by its own (see
// relatives), and left out when either is excluded, as a directory walk leaves out an excluded
// entry.
func (d *dockerIgnore) contextEntries(sourcePath, archiveBasePath string) ([]contextEntry, error) {
	absolute, err := filepath.Abs(sourcePath)
	if err != nil {
		return nil, err
	}
	var views []contextView
	for _, relative := range d.relatives(absolute) {
		var parent []bool
		if relative != "." {
			// Match the directories above the source as BuildKit's walk from the context root would.
			parts := strings.Split(relative, "/")
			for depth := 1; depth < len(parts); depth++ {
				ancestor := strings.Join(parts[:depth], "/")
				var excluded bool
				excluded, parent = d.match(ancestor, parent)
				if excluded && !d.mayIncludeBelow(ancestor) {
					return nil, nil
				}
			}
		}
		views = append(views, contextView{relative: relative, parent: parent})
	}

	var entries []contextEntry
	err = d.walk(absolute, archiveBasePath, views, nil, &entries)
	return entries, err
}

func (d *dockerIgnore) walk(
	localPath, archivePath string, views []contextView, pending []*pendingContextDir, entries *[]contextEntry,
) error {
	info, err := os.Lstat(localPath)
	if err != nil {
		return err
	}
	if !isContextFileType(info) {
		return nil
	}
	entry := contextEntry{localPath: localPath, archivePath: archivePath, info: info}
	// An entry is kept only when the rules keep it under each of its names.
	excluded := false
	mayIncludeBelow := true
	childViews := make([]contextView, 0, len(views))
	for _, view := range views {
		if view.relative == "." {
			childViews = append(childViews, contextView{relative: "."})
			continue
		}
		viewExcluded, results := d.match(view.relative, view.parent)
		childViews = append(childViews, contextView{relative: view.relative, parent: results})
		if viewExcluded {
			excluded = true
			mayIncludeBelow = mayIncludeBelow && d.mayIncludeBelow(view.relative)
		}
	}
	if excluded {
		if !info.IsDir() || !mayIncludeBelow {
			return nil
		}
		pending = append(pending[:len(pending):len(pending)], &pendingContextDir{entry: entry})
	} else {
		for _, directory := range pending {
			if !directory.emitted {
				directory.emitted = true
				*entries = append(*entries, directory.entry)
			}
		}
		pending = nil
		*entries = append(*entries, entry)
	}

	if !info.IsDir() {
		return nil
	}
	children, err := os.ReadDir(localPath)
	if err != nil {
		return err
	}
	for _, child := range children {
		name := child.Name()
		grandchildViews := make([]contextView, len(childViews))
		for i, view := range childViews {
			grandchildViews[i] = view
			if view.relative == "." {
				grandchildViews[i].relative = name
			} else {
				grandchildViews[i].relative = view.relative + "/" + name
			}
		}
		err := d.walk(filepath.Join(localPath, name), filepath.Join(archivePath, name), grandchildViews, pending, entries)
		if err != nil {
			return err
		}
	}
	return nil
}

// isContextFileType reports whether an entry can be part of a build context: a regular file, a
// directory or a symlink. A socket cannot be archived, and reading a FIFO or a device would block
// or never end, so those are left out.
func isContextFileType(info os.FileInfo) bool {
	return info.Mode().IsRegular() || info.IsDir() || info.Mode()&os.ModeSymlink != 0
}

// hashContextEntries computes the hash of exactly the entries the filtered archive holds.
func hashContextEntries(entries []contextEntry, archiveBasePath string) (string, error) {
	hasher := md5.New()
	hasher.Write([]byte(archiveBasePath))
	for _, entry := range entries {
		if err := hashContextEntry(hasher, entry); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", hasher.Sum(nil)), nil
}

func hashContextEntry(hasher hash.Hash, entry contextEntry) error {
	name := filepath.ToSlash(entry.archivePath)
	switch {
	case entry.info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(entry.localPath)
		if err != nil {
			return err
		}
		hasher.Write([]byte("l\x00" + name + "\x00" + target + "\x00"))
	case entry.info.IsDir():
		hasher.Write([]byte("d\x00" + name + "\x00"))
	default:
		hasher.Write([]byte("f\x00" + name + "\x00" + strconv.FormatInt(entry.info.Size(), 10) + "\x00"))
		file, err := os.Open(entry.localPath)
		if err != nil {
			return err
		}
		defer file.Close()
		if _, err := io.Copy(hasher, file); err != nil {
			return err
		}
	}
	return nil
}
