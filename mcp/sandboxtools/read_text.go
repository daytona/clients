// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

type textPage struct {
	path         string
	start, end   int64
	next         int64
	truncated    bool
	lf, crlf     bool
	replacements int
	body         strings.Builder
	marker       string
	os           OS
}

func (page *textPage) read(ctx context.Context, reader *bufio.Reader, input readFileInput) error {
	count, found, err := skipTextLines(ctx, reader, int64(input.Offset))
	if errors.Is(err, ErrBodyLimit) {
		return &localError{"PAYLOAD_TOO_LARGE", "offset exceeds the 64 MiB read limit; " + page.rangeHint()}
	}
	if err != nil || !found {
		if err == nil {
			page.end = count
			page.marker = fmt.Sprintf("offset exceeds EOF; file has %d lines", count)
		}
		return err
	}
	// A 4096-character path cannot fit beside 36000 content characters and a
	// header in 40000. Reserve the actual path plus 512 for header fields and
	// a cut marker. The marker is a header note so file text stays <=36000.
	budget := min(36000, resultBudget-utf8.RuneCountInString(page.path)-512)
	for range input.Limit {
		used, done, lineErr := page.readLine(ctx, reader, budget)
		if lineErr != nil || done {
			return lineErr
		}
		budget -= used
		if budget == 0 {
			break
		}
	}
	_, err = reader.Peek(1)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil && !errors.Is(err, ErrBodyLimit) {
		return err
	}
	page.truncated, page.next = true, page.end+1
	return nil
}

func (page *textPage) readLine(ctx context.Context, reader *bufio.Reader, budget int) (int, bool, error) {
	line := textLine{}
	err := line.read(ctx, reader, budget)
	if err != nil && !errors.Is(err, ErrBodyLimit) && !errors.Is(err, context.DeadlineExceeded) {
		return 0, true, err
	}
	if line.characters == 0 {
		if errors.Is(err, ErrBodyLimit) {
			if page.end >= page.start {
				page.truncated, page.next = true, page.end+1
				return 0, true, nil
			}
			return 0, true, &localError{
				"PAYLOAD_TOO_LARGE",
				"offset exceeds the 64 MiB read limit; " + page.rangeHint(),
			}
		}
		return 0, true, err
	}
	page.end++
	page.lf, page.crlf = page.lf || line.lf, page.crlf || line.crlf
	if line.characters > budget || !line.complete {
		page.cutLine(&line)
		return line.characters, true, nil
	}
	page.body.WriteString(line.text.String())
	page.replacements += line.replacements
	return line.characters, line.eof, nil
}

func (page *textPage) cutLine(line *textLine) {
	prefix := line.text.String()
	omitted := line.characters - utf8.RuneCountInString(prefix)
	count := strconv.Itoa(omitted)
	if !line.complete {
		count = "more than " + count
	}
	page.marker = fmt.Sprintf("[line %d: %s more characters; %s]", page.end, count, page.cutHint())
	page.body.WriteString(prefix)
	page.replacements += line.replacements
	page.truncated = true
	if line.complete {
		page.next = page.end + 1
	}
}

func (page *textPage) result() Result {
	if page.end < page.start && page.start > 1 && page.marker == "" {
		page.marker = fmt.Sprintf("offset exceeds EOF; file has %d lines", page.end)
	}
	ending := "none"
	switch {
	case page.lf && page.crlf:
		ending = "mixed"
	case page.crlf:
		ending = "crlf"
	case page.lf:
		ending = "lf"
	}
	header := fmt.Sprintf("path: %s\nstart_line: %d\nend_line: %d\ntruncated: %t\n",
		page.path, page.start, page.end, page.truncated)
	if page.next != 0 {
		header += fmt.Sprintf("next_offset: %d\n", page.next)
	}
	header += fmt.Sprintf("line_ending: %s\nreplaced_bytes: %d\n", ending, page.replacements)
	if page.marker != "" {
		header += "note: " + page.marker + "\n"
	}
	header += "\n"
	return textResult(header + page.body.String())
}

func (page *textPage) rangeHint() string {
	switch page.os {
	case OSWindows:
		return "use sandbox_exec with Get-Content -Path … | Select-Object -Skip N -First M"
	case OSLinux, OSMacOS:
		return "use sandbox_exec with sed -n '<from>,<to>p'"
	case OSUnknown:
		return "use sandbox_exec to select a file range with the sandbox's native shell"
	default:
		return "use sandbox_exec to select a file range with the sandbox's native shell"
	}
}

func (page *textPage) cutHint() string {
	switch page.os {
	case OSWindows:
		return "use sandbox_exec with Get-Content -Raw and .Substring"
	case OSLinux, OSMacOS:
		return "use sandbox_exec with cut -c or head -c"
	case OSUnknown:
		return "use sandbox_exec to select characters with the sandbox's native shell"
	default:
		return "use sandbox_exec to select characters with the sandbox's native shell"
	}
}
