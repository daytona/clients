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
	"strconv"
	"strings"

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

	ignore := &dockerIgnore{contextRoot: filepath.Dir(absolute), patterns: patterns, onlyPrefixExclusions: true}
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
func (d *dockerIgnore) relative(localPath string) (string, bool) {
	absolute, err := filepath.Abs(localPath)
	if err != nil {
		return "", false
	}
	relative, err := filepath.Rel(d.contextRoot, absolute)
	if err != nil {
		return "", false
	}
	relative = filepath.ToSlash(relative)
	if relative == ".." || strings.HasPrefix(relative, "../") {
		return "", false
	}
	return relative, true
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

// contextEntries lists every entry of a source that the rules keep, parents before children and
// siblings in name order, as the unfiltered archive lists them. Symlinks are kept as links and
// never followed, and a source outside the context root is not filtered at all.
func (d *dockerIgnore) contextEntries(sourcePath, archiveBasePath string) ([]contextEntry, error) {
	absolute, err := filepath.Abs(sourcePath)
	if err != nil {
		return nil, err
	}
	relative, inside := d.relative(absolute)
	var parent []bool
	if inside && relative != "." {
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

	var entries []contextEntry
	err = d.walk(absolute, archiveBasePath, relative, inside, parent, nil, &entries)
	return entries, err
}

func (d *dockerIgnore) walk(
	localPath, archivePath, relative string, inside bool, parent []bool,
	pending []*pendingContextDir, entries *[]contextEntry,
) error {
	info, err := os.Lstat(localPath)
	if err != nil {
		return err
	}
	if !isContextFileType(info) {
		return nil
	}
	entry := contextEntry{localPath: localPath, archivePath: archivePath, info: info}
	excluded := false
	var results []bool
	if inside && relative != "." {
		excluded, results = d.match(relative, parent)
	}
	if excluded {
		if !info.IsDir() || !d.mayIncludeBelow(relative) {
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
		childRelative := name
		if relative != "." {
			childRelative = relative + "/" + name
		}
		err := d.walk(
			filepath.Join(localPath, name), filepath.Join(archivePath, name),
			childRelative, inside, results, pending, entries,
		)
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
