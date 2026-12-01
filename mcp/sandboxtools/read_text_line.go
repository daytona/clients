// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// textLine retains only the requested prefix, even for a file with no newline.
type textLine struct {
	text         strings.Builder
	characters   int
	replacements int
	complete     bool
	eof          bool
	lf, crlf     bool
}

func (line *textLine) read(ctx context.Context, reader *bufio.Reader, budget int) error {
	var previous rune
	for {
		if line.characters%(8<<10) == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		value, size, err := reader.ReadRune()
		if err != nil {
			if errors.Is(err, io.EOF) {
				line.complete, line.eof = true, true
				return nil
			}
			return err
		}
		if line.characters < budget {
			if value == 0 || (value == utf8.RuneError && size == 1) {
				line.replacements++
				value = utf8.RuneError
			}
			line.text.WriteRune(value)
		}
		line.characters++
		if value == '\n' {
			line.complete = true
			line.crlf, line.lf = previous == '\r', previous != '\r'
			return nil
		}
		previous = value
	}
}

func skipTextLines(ctx context.Context, reader *bufio.Reader, offset int64) (bool, error) {
	for line := int64(1); line < offset; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		_, err := reader.ReadSlice('\n')
		switch {
		case err == nil:
			line++
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return false, nil
		default:
			return false, err
		}
	}
	return true, nil
}
