// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	resultBudget = 40000
	jsonBudget   = resultBudget / 2
	errorBudget  = 10000
	jsonLimit    = 1 << 20
	fileLimit    = 64 << 20
	textLimit    = 1 << 20
	imageLimit   = 5 << 20
)

// compactJSON is an encoding boundary; callers supply owned, typed outputs.
func compactJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, fmt.Errorf("encode tool result: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

// ResultCharacters counts Unicode code points in text blocks and compact
// structured JSON, excluding images. JSON uses UTF-8 without HTML escaping:
// transport-specific escaping must not change the semantic content budget.
func ResultCharacters(result *mcp.CallToolResult) (int, error) {
	count := 0
	for _, block := range result.Content {
		if text, ok := block.(*mcp.TextContent); ok {
			count += utf8.RuneCountInString(text.Text)
		}
	}
	if result.StructuredContent != nil {
		data, err := compactJSON(result.StructuredContent)
		if err != nil {
			return 0, err
		}
		count += utf8.RuneCount(data)
	}
	return count, nil
}

func textResult(text string) Result {
	if utf8.RuneCountInString(text) > resultBudget {
		return toolError("PAYLOAD_TOO_LARGE", "result exceeds the character budget; request a smaller range")
	}
	return Result{Tool: &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}}
}

func structuredResult(value any) Result {
	data, err := compactJSON(value)
	if err != nil {
		return toolError("INTERNAL_SERVER_ERROR", "could not encode the tool result")
	}
	if utf8.RuneCount(data) > jsonBudget {
		return toolError("PAYLOAD_TOO_LARGE", "result exceeds the character budget; request a smaller page")
	}
	return Result{Tool: &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}, StructuredContent: json.RawMessage(data),
	}}
}

func toolError(code, message string) Result {
	result := guestError(code, message)
	result.Code = code
	result.Tool.Meta = mcp.Meta{"com.daytona/error_code": code}
	return result
}

func guestError(code, message string) Result {
	return Result{Tool: &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: clipError(code+": "+message, errorBudget)}},
	}}
}

// clipError cuts error text to at most chars characters. The cut never splits
// a run of credential characters (letters, digits and "-._~+/="): it moves back
// to the run's start, so a credential an upstream echoed stays whole, where
// the server can redact it, or is dropped.
func clipError(value string, chars int) string {
	clipped := prefixText(value, chars)
	cut := len(clipped)
	if cut < len(value) && credentialByte(value[cut]) {
		for cut > 0 && credentialByte(value[cut-1]) {
			cut--
		}
	}
	return value[:cut]
}

func credentialByte(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || strings.IndexByte("-._~+/=", b) >= 0
}

func prefixText(value string, chars int) string {
	n := 0
	for i := range value {
		if n == chars {
			return value[:i]
		}
		n++
	}
	return value
}

func withinJSONBudget(value any) bool {
	data, err := compactJSON(value)
	return err == nil && utf8.RuneCount(data) <= jsonBudget
}
