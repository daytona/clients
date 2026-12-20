// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/url"
	"strings"
	"unicode/utf8"
)

// parseFileMultipart reads the answer to a bulk download of paths: one file or
// error part per requested path, keyed (Files) and named (Errors[].Path) by the
// path as it was requested. A part for a path that was not requested, a
// second part for a path, a missing path, a part without a name and data after
// the closing delimiter are ErrBadRequest; a named part of another kind is
// skipped. An error part right after the file part of the same path is a
// failure while that file was sent: the error is reported and the incomplete
// file is not.
func parseFileMultipart(body []byte, contentType string, paths []string) (*BulkReadResult, error) {
	boundary := "DAYTONA-FILE-BOUNDARY"
	if contentType != "" {
		_, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			return nil, badRequest("invalid multipart content type")
		}
		if value := params["boundary"]; value != "" {
			boundary = value
		}
	}
	if !bytes.HasPrefix(body, []byte("--"+boundary)) {
		return nil, badRequest("invalid multipart response boundary")
	}
	parts := bulkReadParts{
		result:  &BulkReadResult{Files: make(map[string][]byte), Errors: []BulkReadError{}},
		matcher: newBulkReadMatcher(paths),
	}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			if epilogueErr := checkNoEpilogue(body, boundary); epilogueErr != nil {
				return nil, epilogueErr
			}
			if missingErr := parts.matcher.finish(); missingErr != nil {
				return nil, missingErr
			}
			return parts.result, nil
		}
		if err != nil {
			return nil, wrapFileMultipartError(err)
		}
		data, readErr := io.ReadAll(part)
		closeErr := part.Close()
		if bodyErr := errors.Join(readErr, closeErr); bodyErr != nil {
			return nil, wrapFileMultipartError(bodyErr)
		}
		if partErr := parts.add(part.Header.Get("Content-Disposition"), data); partErr != nil {
			return nil, partErr
		}
	}
}

func wrapFileMultipartError(err error) *Error {
	result := badRequest("malformed multipart response: " + err.Error())
	result.Err = err
	return result
}

type bulkReadParts struct {
	result       *BulkReadResult
	matcher      *bulkReadMatcher
	previousFile string
	afterFile    bool
}

func (p *bulkReadParts) add(disposition string, data []byte) error {
	afterFile, previousFile := p.afterFile, p.previousFile
	p.afterFile, p.previousFile = false, ""
	if disposition == "" {
		// No version of the response has one: file content cut the part short.
		return bulkReadMismatch("a part without a name")
	}
	_, params, err := mime.ParseMediaType(disposition)
	if err != nil {
		return badRequest("invalid multipart content disposition")
	}
	switch params["name"] {
	case "":
		return bulkReadMismatch("a part without a name")
	case "file":
		filename, nameErr := filePartName(disposition, params)
		if nameErr != nil {
			return nameErr
		}
		requested, takeErr := p.matcher.take(filename)
		if takeErr != nil {
			return takeErr
		}
		p.result.Files[requested] = data
		p.afterFile, p.previousFile = true, requested
	case "error":
		entry, parseErr := parseFileReadError(data)
		if parseErr != nil {
			return parseErr
		}
		requested := previousFile
		if afterFile && namesPath(entry.Path, previousFile) {
			delete(p.result.Files, previousFile)
		} else {
			var takeErr error
			if requested, takeErr = p.matcher.take(entry.Path); takeErr != nil {
				return takeErr
			}
		}
		p.result.Errors = append(p.result.Errors,
			BulkReadError{Path: requested, Message: entry.Message, Code: entry.Code, Source: entry.Source})
	default:
		// Future multipart part types are ignored.
	}
	return nil
}

func bulkReadMismatch(problem string) *Error {
	return badRequest("bulk download response has " + problem)
}

// bulkReadMatcher pairs each part of a bulk download response with one
// requested path. A part names its path as requested, or, from a Windows
// sandbox, with every / written as a backslash.
type bulkReadMatcher struct {
	requested  []string
	unanswered map[string]bool
	windows    map[string][]string
}

func newBulkReadMatcher(paths []string) *bulkReadMatcher {
	matcher := &bulkReadMatcher{unanswered: make(map[string]bool, len(paths)), windows: make(map[string][]string)}
	for _, path := range paths {
		if _, seen := matcher.unanswered[path]; seen {
			continue
		}
		matcher.requested = append(matcher.requested, path)
		matcher.unanswered[path] = true
		if spelling := strings.ReplaceAll(path, "/", `\`); spelling != path {
			matcher.windows[spelling] = append(matcher.windows[spelling], path)
		}
	}
	return matcher
}

// namesPath reports whether spelling names the requested path, as requested
// or in a Windows sandbox's backslash spelling.
func namesPath(spelling, requested string) bool {
	return spelling == requested || spelling == strings.ReplaceAll(requested, "/", `\`)
}

// take marks the requested path that spelling answers and returns it.
func (m *bulkReadMatcher) take(spelling string) (string, error) {
	for _, path := range append([]string{spelling}, m.windows[spelling]...) {
		if m.unanswered[path] {
			m.unanswered[path] = false
			return path, nil
		}
	}
	_, requested := m.unanswered[spelling]
	if _, windows := m.windows[spelling]; requested || windows {
		return "", bulkReadMismatch("a second part for " + spelling)
	}
	return "", bulkReadMismatch("a part for " + spelling + ", which was not requested")
}

func (m *bulkReadMatcher) finish() error {
	for _, path := range m.requested {
		if m.unanswered[path] {
			return bulkReadMismatch("no part for " + path)
		}
	}
	return nil
}

// checkNoEpilogue refuses data after the closing delimiter, which
// multipart.Reader leaves unread. The reader ends at the first line that is
// the closing delimiter (optional spaces or tabs, then a line break or the end
// of the body), so that line must end the body.
func checkNoEpilogue(body []byte, boundary string) error {
	closing := []byte("--" + boundary + "--")
	newline := []byte("\r\n")
	if end := bytes.IndexByte(body, '\n'); end > 0 && body[end-1] != '\r' {
		newline = []byte("\n")
	}
	for start := 0; ; {
		found := bytes.Index(body[start:], closing)
		if found < 0 {
			return bulkReadMismatch("no closing delimiter")
		}
		position := start + found
		start = position + 1
		if position != 0 && !bytes.HasSuffix(body[:position], newline) {
			continue
		}
		rest := body[position+len(closing):]
		line := rest
		if end := bytes.IndexByte(rest, '\n'); end >= 0 {
			line = rest[:end+1]
		}
		trimmed := bytes.TrimLeft(line, " \t")
		if len(trimmed) != 0 && !bytes.Equal(trimmed, newline) {
			continue
		}
		if len(line) != len(rest) {
			return bulkReadMismatch("data after the closing delimiter")
		}
		return nil
	}
}

func filePartName(disposition string, params map[string]string) (string, error) {
	// mime.ParseMediaType silently ignores invalid RFC 5987 encodings. The SDK
	// contract rejects them instead; decode this attribute before using fallback.
	header := disposition + ";"
	start, quoted := 0, false
	for i := 0; i < len(header); i++ {
		if header[i] == '\\' && quoted {
			i++
			continue
		}
		if header[i] == '"' {
			quoted = !quoted
		}
		if header[i] != ';' || quoted {
			continue
		}
		parameter := header[start:i]
		start = i + 1
		name, value, found := strings.Cut(strings.TrimSpace(parameter), "=")
		if found && strings.EqualFold(name, "filename*") {
			value = strings.Trim(value, "\"")
			encoded, valid := strings.CutPrefix(strings.ToLower(value), "utf-8''")
			if !valid {
				return "", badRequest("multipart filename* must use UTF-8")
			}
			// Preserve the original case of the encoded filename.
			decoded, err := url.PathUnescape(value[len(value)-len(encoded):])
			if err != nil || !utf8.ValidString(decoded) {
				return "", badRequest("multipart filename* is not percent-encoded UTF-8")
			}
			return decoded, nil
		}
	}
	filename, exists := params["filename"]
	if !exists {
		return "", badRequest("multipart file part missing filename")
	}
	// Do not call multipart.Part.FileName: it discards directory components.
	return filename, nil
}

func parseFileReadError(data []byte) (BulkReadError, error) {
	if err := checkJSON(data); err != nil {
		return BulkReadError{}, err
	}
	object, err := parseObject(data, "bulk download error")
	if err != nil {
		return BulkReadError{}, err
	}
	path, pathErr := field[string](object, "path", true)
	message, messageErr := field[string](object, "message", true)
	code, codeErr := field[string](object, "code", false)
	source, sourceErr := field[string](object, "source", false)
	return BulkReadError{Path: path, Message: message, Code: code, Source: source},
		errors.Join(pathErr, messageErr, codeErr, sourceErr)
}
