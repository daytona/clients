// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"unicode/utf8"
)

// editedExcerpts walks the original matches, avoiding another replacement-size
// allocation, and projects their positions into the already-written content.
func editedExcerpts(original, edited []byte, replacement textReplacement) []editExcerpt {
	excerpts := make([]editExcerpt, 0, 10)
	offset, shift := 0, 0
	for len(excerpts) < 10 {
		found := bytes.Index(original[offset:], []byte(replacement.old))
		if found < 0 {
			break
		}
		position := offset + found + shift
		excerpts = append(excerpts, excerptAt(edited, position, len(replacement.new)))
		offset += found + len(replacement.old)
		shift += len(replacement.new) - len(replacement.old)
	}
	return excerpts
}

func excerptAt(content []byte, start, length int) editExcerpt {
	left, right := start, start+length
	// Include the edited line plus three complete preceding/following lines.
	for n := 0; left > 0 && n < 4; {
		left--
		if content[left] == '\n' {
			n++
			if n == 4 {
				left++
			}
		}
	}
	following := 0
	if length > 0 && content[right-1] == '\n' {
		following = 1
	}
	for ; right < len(content) && following < 4; right++ {
		if content[right] == '\n' {
			following++
		}
	}
	// Keep context from consuming the entire character budget before the edit.
	left = max(left, start-1000)
	for left < start && !utf8.RuneStart(content[left]) {
		left++
	}
	text := prefixText(string(content[left:min(right, left+8000)]), 2000)
	return editExcerpt{
		StartLine: bytes.Count(content[:left], []byte("\n")) + 1,
		Text:      text,
	}
}
