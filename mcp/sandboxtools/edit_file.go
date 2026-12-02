// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode/utf8"
)

type editInput struct {
	Path       string `json:"path"`
	OldText    string `json:"old_text"`
	NewText    string `json:"new_text"`
	ReplaceAll bool   `json:"replace_all"`
}

type editOutput struct {
	Path            string        `json:"path"`
	Replacements    int           `json:"replacements"`
	Excerpts        []editExcerpt `json:"excerpts"`
	OmittedExcerpts int           `json:"omitted_excerpts"`
	Atomic          bool          `json:"atomic"`
	Note            string        `json:"note,omitempty"`
}

type editExcerpt struct {
	StartLine int    `json:"start_line"`
	Text      string `json:"text"`
}

type textReplacement struct{ old, new string }

func init() { handlers["sandbox_edit_file"] = editFile }

func editFile(ctx context.Context, c *call, raw json.RawMessage) Result {
	var input editInput
	if err := decodeArgs(raw, &input); err != nil {
		return toolError("BAD_REQUEST", err.Error())
	}
	target, err := parsePath(input.Path, 4096)
	if err != nil {
		return c.failure(err)
	}
	if len(input.OldText)+len(input.NewText) > textLimit {
		return toolError("BAD_REQUEST", "old_text and new_text together must fit in 1 MiB")
	}
	absolute, err := c.resolvePath(ctx, target)
	if err != nil {
		return c.failure(err)
	}
	original, err := c.editSource(ctx, absolute)
	if err != nil {
		return c.failure(err)
	}
	replacement, count, err := input.match(original)
	if err != nil {
		return c.failure(err)
	}
	if !replacement.fits(len(original), count) {
		return toolError("PAYLOAD_TOO_LARGE", "the edited file would exceed 1 MiB; use sandbox_exec instead")
	}
	replaced := bytes.ReplaceAll(original, []byte(replacement.old), []byte(replacement.new))
	atomic, err := c.upload(ctx, absolute, replaced)
	if err != nil {
		return c.failure(err)
	}
	output := editOutput{
		Path: absolute, Replacements: count, Atomic: atomic, Note: uploadNote(atomic),
		Excerpts: editedExcerpts(original, replaced, replacement),
	}
	output.OmittedExcerpts = count - len(output.Excerpts)
	for !withinJSONBudget(output) && len(output.Excerpts) > 0 {
		output.Excerpts = output.Excerpts[:len(output.Excerpts)-1]
		output.OmittedExcerpts++
	}
	return structuredResult(output)
}

// match resolves line-ending compatibility and ambiguity before any mutation.
func (input editInput) match(original []byte) (textReplacement, int, error) {
	oldText, newText := input.OldText, input.NewText
	if !bytes.Contains(original, []byte(oldText)) && !strings.ContainsRune(oldText, '\r') {
		oldText = toCRLF(oldText)
	}
	// toCRLF keeps existing CRLFs and lone CRs, so a new text that already
	// carries some of them still gets one line-ending style.
	if strings.Contains(oldText, "\r\n") ||
		(!strings.ContainsRune(oldText, '\n') && bytes.Contains(original, []byte("\r\n"))) {
		newText = toCRLF(newText)
	}
	count := bytes.Count(original, []byte(oldText))
	if !input.ReplaceAll {
		if first := bytes.Index(original, []byte(oldText)); first >= 0 &&
			bytes.Contains(original[first+1:], []byte(oldText)) {
			count = max(count, 2)
		}
	}
	if count == 0 || (count > 1 && !input.ReplaceAll) {
		message := fmt.Sprintf("old_text matched %d occurrences; require exactly one or replace_all", count)
		return textReplacement{}, 0, &localError{"BAD_REQUEST", message}
	}
	return textReplacement{old: oldText, new: newText}, count, nil
}

func (c *call) editSource(ctx context.Context, path string) (content []byte, resultErr error) {
	resp, err := c.do(ctx, requestSpec{
		Path: "/files/download", Query: url.Values{"path": {path}}, Limit: textLimit + 1,
	})
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	content, err = io.ReadAll(resp.Body)
	if len(content) > textLimit {
		return nil, &localError{"PAYLOAD_TOO_LARGE", "the file exceeds 1 MiB; edit it with sandbox_exec"}
	}
	if err != nil {
		return nil, fmt.Errorf("download edit source: %w", err)
	}
	if bytes.IndexByte(content, 0) >= 0 || !utf8.Valid(content) {
		return nil, &localError{"BINARY_FILE", "the file contains binary data; nothing was written"}
	}
	return content, nil
}

// Division proves the multiplication cannot overflow, before allocating output.
func (r textReplacement) fits(size, count int) bool {
	growth := len(r.new) - len(r.old)
	return growth <= 0 || count <= (textLimit-size)/growth
}

func toCRLF(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
}
