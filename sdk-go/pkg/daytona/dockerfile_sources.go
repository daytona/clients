// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	stderrors "errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/daytona/clients/sdk-go/pkg/errors"
)

var (
	copyInstruction    = regexp.MustCompile(`(?i)^\s*COPY\s+`)
	copyFromStage      = regexp.MustCompile(`(?i)--from=`)
	windowsDrivePath   = regexp.MustCompile(`^[A-Za-z]:`)
	errUnbalancedQuote = stderrors.New("unbalanced quoting")
)

// copySource is a local file or directory a COPY instruction reads from the build context.
type copySource struct {
	localPath   string // Path on disk
	archivePath string // Path within the build context archive
}

// expandUserHome expands a leading "~" to the user's home directory.
func expandUserHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, `~\`) {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.WrapDaytonaError(err, fmt.Sprintf("Failed to expand %s: %v", p, err), 0, nil)
	}
	return filepath.Join(home, p[1:]), nil
}

// extractCopySources lists the build context sources of the COPY instructions in a Dockerfile.
//
// Relative sources are resolved against contextDir. When realRoot is not empty, a source that
// names or resolves to something outside it is rejected.
func extractCopySources(dockerfile, contextDir, realRoot string) ([]copySource, error) {
	var sources []copySource
	for _, line := range dockerfileLogicalLines(dockerfile) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		match := copyInstruction.FindStringIndex(line)
		if match == nil || copyFromStage.MatchString(line[match[1]:]) {
			continue
		}
		// Heredoc COPY instructions carry inline content, not file references.
		if strings.Contains(line, "<<") {
			continue
		}

		copySources, ok := parseCopySources(line)
		if !ok {
			continue
		}
		for _, source := range copySources {
			if realRoot != "" {
				if err := ensureSourceWithinContext(source); err != nil {
					return nil, err
				}
			}

			absolute := filepath.IsAbs(source) || strings.HasPrefix(source, "/")
			pattern := source
			globPattern := source
			if !absolute {
				pattern = filepath.Join(contextDir, source)
				// Only the source is a pattern; the context directory is matched literally.
				globPattern = filepath.Join(escapeGlob(contextDir), source)
			}

			matches, err := filepath.Glob(globPattern)
			if err != nil || len(matches) == 0 {
				// A source that matches nothing is kept, so that the upload reports it missing.
				matches = []string{pattern}
			}
			for _, match := range matches {
				if err := ensureWithinBuildContext(realRoot, match); err != nil {
					return nil, err
				}
				sources = append(sources, copySource{localPath: match, archivePath: copyArchivePath(match, contextDir, absolute)})
			}
		}
	}
	return sources, nil
}

// escapeGlob escapes the characters filepath.Glob would read as a pattern. Windows has no glob
// escape, so a path there is left as it is.
func escapeGlob(path string) string {
	if filepath.Separator == '\\' {
		return path
	}
	// Byte by byte, so that bytes which are not valid UTF-8 are copied unchanged.
	var escaped strings.Builder
	for i := 0; i < len(path); i++ {
		if strings.IndexByte(`*?[\`, path[i]) >= 0 {
			escaped.WriteByte('\\')
		}
		escaped.WriteByte(path[i])
	}
	return escaped.String()
}

// copyArchivePath is where Docker looks for a COPY source in the build context: a relative source
// below the context root, and an absolute one at its path without the leading separator.
func copyArchivePath(localPath, contextDir string, absolute bool) string {
	if absolute {
		withoutVolume := localPath[len(filepath.VolumeName(localPath)):]
		return strings.TrimLeft(filepath.ToSlash(withoutVolume), "/")
	}
	relative, err := filepath.Rel(contextDir, localPath)
	if err != nil {
		return filepath.ToSlash(localPath)
	}
	return filepath.ToSlash(relative)
}

// ensureSourceWithinContext rejects a COPY source that names something outside the build context.
//
// This is decided on the source itself, before anything is read, so that a source is accepted or
// rejected the same way whether or not it exists on disk.
func ensureSourceWithinContext(source string) error {
	// A backslash is a separator on Windows, so fold it before deciding: otherwise
	// "..\secret.txt" reads as an ordinary filename here and as a traversal there.
	candidate := strings.ReplaceAll(source, `\`, "/")
	normalized := path.Clean(candidate)
	if path.IsAbs(candidate) || windowsDrivePath.MatchString(source) || normalized == ".." ||
		strings.HasPrefix(normalized, "../") {
		return errors.NewDaytonaError(fmt.Sprintf("forbidden path outside the build context: %s", source), 0, nil)
	}
	return nil
}

// ensureWithinBuildContext rejects a source that resolves outside the build context, for example
// through a symlinked parent directory. realRoot is empty unless the caller asked for a strict
// build context.
func ensureWithinBuildContext(realRoot, candidate string) error {
	if realRoot == "" {
		return nil
	}
	// A path that does not exist cannot be archived.
	if _, err := os.Lstat(candidate); err != nil {
		return nil
	}
	resolved, err := realPath(candidate)
	if err != nil {
		// A symlink whose target is missing still leaves the context.
		return errors.NewDaytonaError(fmt.Sprintf("forbidden path outside the build context: %s", candidate), 0, nil)
	}
	relative, err := filepath.Rel(realRoot, resolved)
	outside := err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))
	// A case-insensitive filesystem may spell the context in another case in the two paths.
	if _, within := relativeBySameFile(resolved, realRoot); outside && !within {
		return errors.NewDaytonaError(fmt.Sprintf("forbidden path outside the build context: %s", resolved), 0, nil)
	}
	return nil
}

// dockerfileLogicalLines joins backslash-continued physical lines into logical instruction lines.
func dockerfileLogicalLines(dockerfile string) []string {
	var lines []string
	var current *string
	for _, physical := range strings.Split(dockerfile, "\n") {
		physical = strings.TrimSuffix(physical, "\r")
		isComment := strings.HasPrefix(strings.TrimLeftFunc(physical, unicode.IsSpace), "#")
		if current != nil && (strings.TrimSpace(physical) == "" || isComment) {
			// Docker drops empty and comment lines inside a continued instruction.
			continue
		}
		stripped := strings.TrimRightFunc(physical, unicode.IsSpace)
		// A trailing backslash on a comment line is literal; comments never continue.
		continued := !isComment && strings.HasSuffix(stripped, `\`)
		segment := physical
		if continued {
			segment = stripped[:len(stripped)-1]
		}
		if current == nil {
			current = &segment
		} else {
			joined := *current + segment
			current = &joined
		}
		if !continued {
			lines = append(lines, *current)
			current = nil
		}
	}
	if current != nil {
		lines = append(lines, *current)
	}
	return lines
}

// parseCopySources returns the sources of a COPY instruction, or false when it cannot be parsed.
func parseCopySources(line string) ([]string, bool) {
	parts := strings.TrimSpace(strings.TrimSpace(line)[4:])
	// Skip leading flags. Value-taking flags use the --flag=value form and boolean flags stand
	// alone, so a flag never consumes the token that follows it.
	for strings.HasPrefix(parts, "--") {
		end := strings.IndexFunc(parts, unicode.IsSpace)
		if end < 0 {
			parts = ""
			break
		}
		parts = strings.TrimSpace(parts[end:])
	}

	var elements []string
	if strings.HasPrefix(parts, "[") {
		var decoded []any
		if err := json.Unmarshal([]byte(parts), &decoded); err != nil {
			return nil, false
		}
		for _, element := range decoded {
			text, ok := element.(string)
			if !ok {
				return nil, false
			}
			elements = append(elements, text)
		}
	} else {
		var err error
		if elements, err = splitShellWords(parts); err != nil {
			return nil, false
		}
	}
	if len(elements) < 2 {
		return nil, false
	}
	return elements[:len(elements)-1], true
}

// splitShellWords splits text into words the way POSIX shells quote them: single quotes are
// literal, a backslash escapes the next character, and inside double quotes it escapes only a
// double quote or a backslash.
func splitShellWords(text string) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord := false
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		switch char := runes[i]; char {
		case ' ', '\t', '\n', '\r':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		case '\\':
			if i+1 >= len(runes) {
				return nil, errUnbalancedQuote
			}
			i++
			word.WriteRune(runes[i])
			inWord = true
		case '\'':
			end := i + 1
			for end < len(runes) && runes[end] != '\'' {
				end++
			}
			if end >= len(runes) {
				return nil, errUnbalancedQuote
			}
			word.WriteString(string(runes[i+1 : end]))
			i = end
			inWord = true
		case '"':
			i++
			for ; i < len(runes) && runes[i] != '"'; i++ {
				if runes[i] == '\\' && i+1 < len(runes) && (runes[i+1] == '"' || runes[i+1] == '\\') {
					i++
				}
				word.WriteRune(runes[i])
			}
			if i >= len(runes) {
				return nil, errUnbalancedQuote
			}
			inWord = true
		default:
			word.WriteRune(char)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, nil
}
