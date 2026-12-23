// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package dockerignore filters a Docker build context with the rules of its ignore file.
//
// Matching follows Docker's own rules (moby/patternmatcher and the BuildKit context walker), not
// .gitignore rules: every pattern is anchored at the context root, "*" and "?" never cross a "/",
// "**" spans any number of directories, a later "!" rule re-includes what an earlier rule
// excluded, and a rule that matches a directory excludes everything below it. A pattern Docker
// rejects fails the build instead of being skipped.
package dockerignore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FileName is the name of the ignore file at the root of a build context.
const FileName = ".dockerignore"

// literalChars are the regexp metacharacters Docker escapes so that they match literally. Its
// escape table is meant to cover "{", "|" and "}" too but overflows for them, so those reach the
// regexp unescaped.
const literalChars = ".+()$"

// wildcardChars make a pattern more than a plain path prefix.
const wildcardChars = "*[]?^\\"

type matchType int

const (
	matchExact matchType = iota
	matchPrefix
	matchSuffix
	matchRegexp
)

type pattern struct {
	cleaned   string
	exclusion bool
	matchType matchType
	regexp    *regexp.Regexp
}

func (p *pattern) match(relative string) bool {
	switch p.matchType {
	case matchExact:
		return relative == p.cleaned
	case matchPrefix:
		return strings.HasPrefix(relative, p.cleaned[:len(p.cleaned)-2])
	case matchSuffix:
		suffix := p.cleaned[2:]
		return strings.HasSuffix(relative, suffix) || (strings.HasPrefix(suffix, "/") && relative == suffix[1:])
	default:
		return p.regexp.MatchString(relative)
	}
}

func (p *pattern) withoutTrailingGlob() string {
	return strings.TrimSuffix(strings.TrimSuffix(p.cleaned, "/**"), "/*")
}

// compilePattern turns one cleaned pattern into a matcher the way moby/patternmatcher does, but
// eagerly, so that a pattern Docker rejects is reported up front.
func compilePattern(cleaned string, exclusion bool) (*pattern, error) {
	if _, err := filepath.Match(cleaned, "."); err != nil {
		return nil, err
	}

	var regex strings.Builder
	regex.WriteString("^")
	kind := matchExact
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
					if kind == matchExact {
						kind = matchPrefix
					} else {
						regex.WriteString(".*")
						kind = matchRegexp
					}
				} else {
					regex.WriteString("(.*/)?")
					kind = matchRegexp
				}
				if i == 0 {
					kind = matchSuffix
				}
			} else {
				regex.WriteString("[^/]*")
				kind = matchRegexp
			}
		case char == '?':
			regex.WriteString("[^/]")
			kind = matchRegexp
		case strings.ContainsRune(literalChars, char):
			regex.WriteString(`\` + string(char))
		case char == '\\':
			if position < len(runes) {
				regex.WriteString(`\` + string(runes[position]))
				position++
				kind = matchRegexp
			} else {
				regex.WriteString(`\`)
			}
		case char == '[' || char == ']':
			regex.WriteRune(char)
			kind = matchRegexp
		default:
			regex.WriteRune(char)
		}
	}

	compiled := &pattern{cleaned: cleaned, exclusion: exclusion, matchType: kind}
	if kind == matchRegexp {
		re, err := regexp.Compile(regex.String() + "$")
		if err != nil {
			return nil, err
		}
		compiled.regexp = re
	}
	return compiled, nil
}

// parse reads ignore file content into patterns, in file order, the way Docker's
// ignorefile.ReadAll and patternmatcher.New do.
func parse(content, source string) ([]*pattern, error) {
	var patterns []*pattern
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

		compiled, err := newPattern(line)
		if compiled == nil && err == nil {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s:%d: invalid pattern %q: %w", source, lineNumber+1, strings.TrimSpace(rawLine), err)
		}
		patterns = append(patterns, compiled)
	}
	return patterns, nil
}

// newPattern reads one pattern of the ignore file the way Docker's matcher does. It cleans the
// pattern again, "!" included, and reads the "!" anew, so "!/" becomes the illegal "!" and "/!a"
// re-includes "a". It returns nil for a pattern that is left empty.
func newPattern(line string) (*pattern, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil, nil
	}
	line = path.Clean(line)
	exclusion := line[0] == '!'
	if exclusion {
		if len(line) == 1 {
			return nil, errors.New(`illegal exclusion pattern: "!"`)
		}
		line = line[1:]
	}
	return compilePattern(line, exclusion)
}

// Rules holds the ignore rules of one build context. A context without an ignore file has Rules
// with no patterns, which exclude nothing; so does a nil *Rules.
type Rules struct {
	// root is the context directory as given; realRoot is the same directory with links resolved.
	root                 string
	realRoot             string
	file                 string
	found                bool
	patterns             []*pattern
	hasExclusions        bool
	onlyPrefixExclusions bool
	// legacy holds the lines of the ignore file as earlier CLI versions read them.
	legacy []string
}

// Load reads the ignore rules for a build from the Dockerfile at dockerfilePath, whose
// directory is the build context. As in Docker, an ignore file named after the Dockerfile
// ("Dockerfile.dockerignore" for "Dockerfile") next to it takes the place of the context's
// .dockerignore, even when it holds no rules. A pattern Docker rejects, or an ignore file that
// exists but cannot be read, is an error.
func Load(dockerfilePath string) (*Rules, error) {
	absolute, err := filepath.Abs(dockerfilePath)
	if err != nil {
		return nil, err
	}
	contextRoot := filepath.Dir(absolute)
	ignoreFile := filepath.Join(contextRoot, filepath.Base(absolute)+FileName)
	exists, err := fileExists(ignoreFile)
	if err != nil {
		return nil, err
	}
	if !exists {
		ignoreFile = filepath.Join(contextRoot, FileName)
	}
	return LoadFile(ignoreFile, contextRoot)
}

// LoadFile reads the rules at ignoreFile for the build context at contextRoot. A missing file
// gives rules that exclude nothing; one that exists but cannot be read is an error, so that the
// build does not go ahead without the rules it holds.
func LoadFile(ignoreFile, contextRoot string) (*Rules, error) {
	root, err := filepath.Abs(contextRoot)
	if err != nil {
		return nil, err
	}
	realRoot, err := RealPath(root)
	if err != nil {
		realRoot = root
	}
	rules := &Rules{root: root, realRoot: realRoot, file: ignoreFile, onlyPrefixExclusions: true}

	exists, err := fileExists(ignoreFile)
	if err != nil || !exists {
		return rules, err
	}
	content, err := os.ReadFile(ignoreFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", ignoreFile, err)
	}
	patterns, err := parse(string(content), ignoreFile)
	if err != nil {
		return nil, err
	}
	rules.found = true
	rules.patterns = patterns
	rules.legacy = legacyLines(string(content))
	for _, p := range patterns {
		if !p.exclusion {
			continue
		}
		rules.hasExclusions = true
		if strings.ContainsAny(p.withoutTrailingGlob(), wildcardChars) {
			rules.onlyPrefixExclusions = false
		}
	}
	return rules, nil
}

// fileExists reports whether an ignore file is present. A missing file is not an error; any other
// failure to read its status is, and so is something other than a regular file under that name.
func fileExists(name string) (bool, error) {
	info, err := os.Stat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("failed to read %s: %w", name, err)
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("failed to read %s: not a regular file", name)
	}
	return true, nil
}

// Empty reports whether the rules exclude nothing.
func (r *Rules) Empty() bool {
	return r == nil || len(r.patterns) == 0
}

// Relative returns localPath relative to the context root with "/" separators, or false when it
// lies outside the context. Links in the parent directories of localPath are resolved first, and
// the result is taken against the resolved context root, so a path that reaches a file through a
// linked directory is matched by the name the file has in the context. The last element is not
// resolved: a link is matched by its own name. Each element is spelled as its directory lists
// it, so on a case-insensitive filesystem a source written in another case gets the name the
// rules see.
func (r *Rules) Relative(localPath string) (string, bool) {
	if r == nil {
		return "", false
	}
	absolute, err := filepath.Abs(localPath)
	if err != nil {
		return "", false
	}
	if absolute == r.root {
		return ".", true
	}
	parent, base := filepath.Dir(absolute), filepath.Base(absolute)
	if realParent, err := RealPath(parent); err == nil {
		parent = realParent
	}
	return relativeTo(filepath.Join(parent, base), r.realRoot)
}

func relativeTo(absolute, root string) (string, bool) {
	relative, err := filepath.Rel(root, absolute)
	if err != nil || isOutside(filepath.ToSlash(relative)) {
		// On a case-insensitive file system the two can name the same directory in different
		// cases, for example through a link whose target spells the context in another case.
		var found bool
		if relative, found = relativeBySameFile(absolute, root); !found {
			return "", false
		}
	}
	return onDiskRelative(root, filepath.ToSlash(relative)), true
}

func isOutside(relative string) bool {
	return relative == ".." || strings.HasPrefix(relative, "../")
}

// WithinBySameFile reports whether root, or a directory that is the same file, is path or one of
// its parents. On a case-insensitive file system the two can spell the same directory in different
// cases.
func WithinBySameFile(path, root string) bool {
	_, within := relativeBySameFile(path, root)
	return within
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

// match matches a context-relative path the way BuildKit does while it walks the context.
//
// parent holds, per pattern, whether it matched the parent directory (nil for an entry at the
// context root). It returns whether the path is excluded and the per-pattern results to pass on
// to its children. A pattern that matched a parent applies to every entry below it, and one
// skipped at the parent is checked against the entry itself only.
func (r *Rules) match(relative string, parent []bool) (bool, []bool) {
	excluded := false
	results := make([]bool, len(r.patterns))
	for i, p := range r.patterns {
		matched := parent != nil && parent[i]
		if !matched {
			// An exclusion can only change an excluded path, an inclusion an included one.
			if p.exclusion != excluded {
				continue
			}
			matched = p.match(relative)
		}
		results[i] = matched
		if matched {
			excluded = !p.exclusion
		}
	}
	return excluded, results
}

// Excludes reports whether a context-relative path is excluded, given the directories above it.
func (r *Rules) Excludes(relative string) bool {
	if r == nil || relative == "." {
		// Docker never excludes the context root itself.
		return false
	}
	parts := strings.Split(relative, "/")
	var parent []bool
	for depth := 1; depth < len(parts); depth++ {
		_, parent = r.match(strings.Join(parts[:depth], "/"), parent)
	}
	excluded, _ := r.match(relative, parent)
	return excluded
}

// MayIncludeBelow reports whether a later "!" rule could re-include something inside an excluded
// directory.
func (r *Rules) MayIncludeBelow(relativeDir string) bool {
	if r == nil || !r.hasExclusions {
		return false
	}
	if !r.onlyPrefixExclusions {
		return true
	}
	dirSlash := relativeDir + "/"
	for _, p := range r.patterns {
		if p.exclusion && strings.HasPrefix(p.withoutTrailingGlob()+"/", dirSlash) {
			return true
		}
	}
	return false
}

// Relatives returns every name localPath has in the context: the one Relative returns and the one
// it is written with. A source is left out when the rules exclude either name, since Docker sends
// it under neither. It is empty when localPath lies outside the context.
func (r *Rules) Relatives(localPath string) []string {
	var names []string
	if resolved, inside := r.Relative(localPath); inside {
		names = append(names, resolved)
	}
	if r == nil {
		return names
	}
	absolute, err := filepath.Abs(localPath)
	if err != nil {
		return names
	}
	if written, inside := relativeTo(absolute, r.root); inside && (len(names) == 0 || names[0] != written) {
		names = append(names, written)
	}
	return names
}

// Source applies the ignore rules to the entries of one source of the build context, under every
// name the source has in the context.
type Source struct {
	rules *Rules
	bases []string
	// own is the .dockerignore at the root of a directory source, which earlier CLI versions
	// applied to that source. It applies on top of the context's rules, matched from the source
	// directory, both with Docker's rules and as earlier versions read it (see legacyExcludes), so
	// that nothing those versions left out is uploaded.
	own *Rules
}

// Source returns the view of the rules for the source at localPath, and false for a source
// outside the context, which the context's rules do not filter.
func (r *Rules) Source(localPath string) (Source, bool) {
	bases := r.Relatives(localPath)
	if len(bases) == 0 {
		return Source{}, false
	}
	return Source{rules: r, bases: bases}, true
}

// WithOwn returns the source with the ignore file at the root of the source directory applied on
// top of the context's rules.
func (s Source) WithOwn(own *Rules) Source {
	s.own = own
	return s
}

// LoadOwn reads the .dockerignore at the root of the directory dir, which earlier CLI versions
// applied to dir when they archived it, for use with [Source.WithOwn]. Its lines always apply as
// those versions read them; its rules also apply with Docker's rules when Docker accepts them.
// It returns nil when there is no such file.
func LoadOwn(dir string) (*Rules, error) {
	ignoreFile := filepath.Join(dir, FileName)
	exists, err := fileExists(ignoreFile)
	if err != nil || !exists {
		return nil, err
	}
	own, err := LoadFile(ignoreFile, dir)
	if err == nil {
		return own, nil
	}
	content, readErr := os.ReadFile(ignoreFile)
	if readErr != nil {
		return nil, fmt.Errorf("failed to read %s: %w", ignoreFile, readErr)
	}
	// Docker rejects a pattern in it; earlier versions applied the file anyway.
	root, absErr := filepath.Abs(dir)
	if absErr != nil {
		return nil, absErr
	}
	return &Rules{root: root, realRoot: root, file: ignoreFile, found: true, legacy: legacyLines(string(content))}, nil
}

// AppliesOwn reports whether the .dockerignore at the root of the directory source dir applies on
// top of these rules. It always does, except for the context root's own file when a
// Dockerfile-specific ignore file takes its place, as Docker documents.
func (r *Rules) AppliesOwn(dir string) bool {
	if r == nil {
		return true
	}
	if relative, inside := r.Relative(dir); inside && relative == "." {
		return r.file == filepath.Join(r.root, FileName)
	}
	return true
}

// HasIgnoreFile reports whether an ignore file applies to the source, even one without rules.
func (s Source) HasIgnoreFile() bool {
	return (s.rules != nil && s.rules.found) || (s.own != nil && s.own.found)
}

func contextPath(base, entry string) string {
	entry = filepath.ToSlash(entry)
	switch {
	case entry == "." || entry == "":
		return base
	case base == ".":
		return entry
	default:
		return base + "/" + entry
	}
}

// Excludes reports whether an entry of the source, given relative to the source ("." for the
// source itself), is excluded under any of its names.
func (s Source) Excludes(entry string) bool {
	for _, base := range s.bases {
		if s.rules.Excludes(contextPath(base, entry)) {
			return true
		}
	}
	if s.own != nil {
		relative := contextPath(".", entry)
		if s.own.Excludes(relative) || s.own.legacyExcludes(relative) {
			return true
		}
	}
	return false
}

// MayIncludeBelow reports whether something inside an excluded directory entry of the source
// could be re-included under every name that excludes it.
func (s Source) MayIncludeBelow(entry string) bool {
	for _, base := range s.bases {
		relative := contextPath(base, entry)
		if s.rules.Excludes(relative) && !s.rules.MayIncludeBelow(relative) {
			return false
		}
	}
	if s.own != nil {
		relative := contextPath(".", entry)
		if (s.own.Excludes(relative) || s.own.legacyExcludes(relative)) && !s.own.MayIncludeBelow(relative) {
			return false
		}
	}
	return true
}

// legacyLines returns the patterns of an ignore file as earlier CLI versions read them.
func legacyLines(content string) []string {
	var patterns []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		patterns = append(patterns, line)
	}
	return patterns
}

// legacyExcludes reports whether earlier CLI versions left out an entry, given relative to the
// directory the ignore file sits in. Those versions skipped a directory they matched together with
// everything below it, so an entry below such a directory is left out too. They read a "!" rule as
// a plain name; the one exception kept here is an entry that Docker's rules exclude and a "!" rule
// of the same file then re-includes, which the file asks for explicitly. A "!" rule that only
// matches an entry Docker never excluded does not bring back what those versions left out.
func (r *Rules) legacyExcludes(relative string) bool {
	if r == nil || relative == "." || !legacyMatchesPathOrParent(relative, r.legacy) {
		return false
	}
	return r.Excludes(relative) || !r.excludesWithoutExceptions(relative)
}

// excludesWithoutExceptions reports whether a rule other than a "!" rule matches the entry or one of
// its parent directories, that is whether Docker would exclude it if the file had no "!" rules.
func (r *Rules) excludesWithoutExceptions(relative string) bool {
	for path := relative; path != "."; path = parentOf(path) {
		for _, p := range r.patterns {
			if !p.exclusion && p.match(path) {
				return true
			}
		}
	}
	return false
}

func legacyMatchesPathOrParent(relative string, patterns []string) bool {
	for path := relative; path != "."; path = parentOf(path) {
		if legacyMatch(path, patterns) {
			return true
		}
	}
	return false
}

func parentOf(relative string) string {
	if i := strings.LastIndex(relative, "/"); i >= 0 {
		return relative[:i]
	}
	return "."
}

// legacyMatch is the matcher of earlier CLI versions, kept so that a directory's own ignore file
// leaves out what it always did. It matches a pattern without a "/" against the base name of the
// entry at any depth, for one.
func legacyMatch(filePath string, patterns []string) bool {
	for _, pattern := range patterns {
		pattern = filepath.ToSlash(pattern)

		if strings.HasSuffix(pattern, "/") {
			pattern = strings.TrimSuffix(pattern, "/")
			if strings.HasPrefix(filePath, pattern+"/") || filePath == pattern {
				return true
			}
			continue
		}

		if strings.Contains(pattern, "**") {
			parts := strings.Split(pattern, "**")
			if len(parts) == 2 {
				prefix := strings.TrimSuffix(parts[0], "/")
				suffix := strings.TrimPrefix(parts[1], "/")
				switch {
				case prefix == "" && suffix != "":
					if strings.Contains(filePath, "/"+suffix) || strings.HasSuffix(filePath, suffix) || filePath == suffix {
						return true
					}
				case prefix != "" && suffix == "":
					if strings.HasPrefix(filePath, prefix+"/") || filePath == prefix {
						return true
					}
				case prefix != "" && suffix != "":
					if strings.HasPrefix(filePath, prefix+"/") && (strings.Contains(filePath, "/"+suffix) || strings.HasSuffix(filePath, suffix)) {
						return true
					}
				}
			}
			continue
		}

		if strings.Contains(pattern, "*") {
			if matched, err := filepath.Match(pattern, filepath.Base(filePath)); err == nil && matched {
				return true
			}
			if matched, err := filepath.Match(pattern, filePath); err == nil && matched {
				return true
			}
			continue
		}

		if filePath == pattern || strings.HasPrefix(filePath, pattern+"/") || filepath.Base(filePath) == pattern {
			return true
		}
	}
	return false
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
// the listed entry that is the same file, else name.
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
	// Another case of the name first; then any other name of the same entry, such as a Windows
	// short name or another Unicode form.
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
// case-insensitive file system, a Windows short name (which holds a "~") or a non-ASCII name that
// another Unicode form can stand for; an ASCII name whose other case is not the same entry is the
// listed name.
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
	swapped := swapCase(name)
	if swapped == name {
		return false
	}
	other, err := os.Lstat(filepath.Join(dir, swapped))
	return err == nil && os.SameFile(info, other)
}

func swapCase(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, name)
}
