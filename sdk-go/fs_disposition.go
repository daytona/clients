// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The Python and TypeScript SDKs read a part's Content-Disposition with the
// same rules (_content_disposition_params, contentDispositionParams), so all
// three SDKs agree on every header.

const (
	mimeTSpecials = `()<>@,;:\"/[]?=`
)

func invalidDisposition() *Error {
	return badRequest("invalid multipart content disposition")
}

// mimeToken splits a leading RFC 2045 token from the rest, as mime.ParseMediaType does.
func mimeToken(text string) (token, rest string) {
	end := 0
	for end < len(text) && mimeTokenByte(text[end]) {
		end++
	}
	return text[:end], text[end:]
}

func mimeTokenByte(char byte) bool {
	return char > ' ' && char < 0x7f && strings.IndexByte(mimeTSpecials, char) < 0
}

// mimeValue splits a token or quoted-string parameter value from the rest.
func mimeValue(text string) (value, rest string, ok bool) {
	if !strings.HasPrefix(text, `"`) {
		token, after := mimeToken(text)
		return token, after, token != ""
	}
	var builder strings.Builder
	for index := 1; index < len(text); index++ {
		char := text[index]
		switch {
		case char == '"':
			return builder.String(), text[index+1:], true
		// A backslash escapes only a tspecial; before anything else it is a literal backslash.
		case char == '\\' && index+1 < len(text) && strings.IndexByte(mimeTSpecials, text[index+1]) >= 0:
			index++
			builder.WriteByte(text[index])
		case char == '\r' || char == '\n':
			return "", "", false
		default:
			builder.WriteByte(char)
		}
	}
	return "", "", false
}

// dispositionParams reads the parameters of a Content-Disposition header
// (lower-case names); filename* is kept raw. RFC 2231 forms (name*, name*0,
// filename*0*) are not sent and are refused; only the RFC 5987 filename* is read.
func dispositionParams(header string) (map[string]string, error) {
	base, _, _ := strings.Cut(header, ";")
	if !utf8.ValidString(header) || !validDispositionType(base) {
		return nil, invalidDisposition()
	}
	params := make(map[string]string)
	text := header[len(base):]
	for strings.TrimLeftFunc(text, unicode.IsSpace) != "" {
		text = strings.TrimLeftFunc(text, unicode.IsSpace)
		if !strings.HasPrefix(text, ";") {
			return nil, invalidDisposition()
		}
		text = strings.TrimLeftFunc(text[1:], unicode.IsSpace)
		if text == "" {
			break
		}
		name, afterName := mimeToken(text)
		text = strings.TrimLeftFunc(afterName, unicode.IsSpace)
		if name == "" || !strings.HasPrefix(text, "=") {
			return nil, invalidDisposition()
		}
		value, afterValue, ok := mimeValue(strings.TrimLeftFunc(text[1:], unicode.IsSpace))
		if !ok {
			return nil, invalidDisposition()
		}
		text = afterValue
		name = strings.ToLower(name)
		if strings.Contains(name, "*") && name != "filename*" {
			return nil, invalidDisposition()
		}
		if existing, seen := params[name]; seen && existing != value {
			return nil, invalidDisposition()
		}
		params[name] = value
	}
	return params, nil
}

// validDispositionType reports whether base is one token, or two joined by a slash.
func validDispositionType(base string) bool {
	disposition, rest := mimeToken(strings.TrimFunc(base, unicode.IsSpace))
	if strings.HasPrefix(rest, "/") {
		subtype, after := mimeToken(rest[1:])
		rest = after
		if subtype == "" {
			rest = "/"
		}
	}
	return disposition != "" && rest == ""
}

// filePartName is the path a file part names: filename* (UTF-8, percent-encoded)
// when present, else filename.
func filePartName(params map[string]string) (string, error) {
	raw, extended := params["filename*"]
	if !extended {
		filename, exists := params["filename"]
		if !exists {
			return "", badRequest("multipart file part missing filename")
		}
		return filename, nil
	}
	// RFC 5987: charset'language'value; any language tag is accepted.
	fields := strings.SplitN(raw, "'", 3)
	if len(fields) != 3 || !strings.EqualFold(fields[0], "utf-8") {
		return "", badRequest("expected bulk download file part: filename* must use UTF-8")
	}
	decoded, err := url.PathUnescape(fields[2])
	if err != nil || !utf8.ValidString(decoded) {
		return "", badRequest("expected bulk download file part: filename* is not valid percent-encoded UTF-8")
	}
	return decoded, nil
}
