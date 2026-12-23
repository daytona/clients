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
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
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
	patterns             []*pattern
	hasExclusions        bool
	onlyPrefixExclusions bool
}

// Load reads the ignore rules for a build from the Dockerfile at dockerfilePath, whose
// directory is the build context. As in Docker, an ignore file named after the Dockerfile
// ("Dockerfile.dockerignore" for "Dockerfile") next to it takes the place of the context's
// .dockerignore, even when it holds no rules. A pattern Docker rejects is an error.
func Load(dockerfilePath string) (*Rules, error) {
	absolute, err := filepath.Abs(dockerfilePath)
	if err != nil {
		return nil, err
	}
	contextRoot := filepath.Dir(absolute)
	ignoreFile := filepath.Join(contextRoot, filepath.Base(absolute)+FileName)
	if !isFile(ignoreFile) {
		ignoreFile = filepath.Join(contextRoot, FileName)
	}
	return LoadFile(ignoreFile, contextRoot)
}

// LoadFile reads the rules at ignoreFile for the build context at contextRoot. A missing file
// gives rules that exclude nothing.
func LoadFile(ignoreFile, contextRoot string) (*Rules, error) {
	root, err := filepath.Abs(contextRoot)
	if err != nil {
		return nil, err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		realRoot = root
	}
	rules := &Rules{root: root, realRoot: realRoot, onlyPrefixExclusions: true}

	if !isFile(ignoreFile) {
		return rules, nil
	}
	content, err := os.ReadFile(ignoreFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", ignoreFile, err)
	}
	patterns, err := parse(string(content), ignoreFile)
	if err != nil {
		return nil, err
	}
	rules.patterns = patterns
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

// Empty reports whether the rules exclude nothing.
func (r *Rules) Empty() bool {
	return r == nil || len(r.patterns) == 0
}

func isFile(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.Mode().IsRegular()
}

// Relative returns localPath relative to the context root with "/" separators, or false when it
// lies outside the context. Links in the parent directories of localPath are resolved first, and
// the result is taken against the resolved context root, so a path that reaches a file through a
// linked directory is matched by the name the file has in the context. The last element is not
// resolved: a link is matched by its own name.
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
	if realParent, err := filepath.EvalSymlinks(parent); err == nil {
		parent = realParent
	}
	relative, err := filepath.Rel(r.realRoot, filepath.Join(parent, base))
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
	written, err := filepath.Rel(r.root, absolute)
	if err != nil {
		return names
	}
	written = filepath.ToSlash(written)
	if written == ".." || strings.HasPrefix(written, "../") {
		return names
	}
	if len(names) == 0 || names[0] != written {
		names = append(names, written)
	}
	return names
}

// Source applies the rules to the entries of one source of the build context, under every name
// the source has in the context.
type Source struct {
	rules *Rules
	bases []string
}

// Source returns the view of the rules for the source at localPath, and false for a source
// outside the context, which the rules do not filter.
func (r *Rules) Source(localPath string) (Source, bool) {
	bases := r.Relatives(localPath)
	if len(bases) == 0 {
		return Source{}, false
	}
	return Source{rules: r, bases: bases}, true
}

// Empty reports whether the rules exclude nothing in this source.
func (s Source) Empty() bool {
	return s.rules.Empty()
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
	return true
}
