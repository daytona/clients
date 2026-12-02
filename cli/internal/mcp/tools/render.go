// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
)

const (
	ResultBudget = 40000
	JSONBudget   = ResultBudget / 2
	ErrorBudget  = 10000
)

type ToolError struct{ Code, Message string }

func (e *ToolError) Error() string { return e.Message }

func invalid(message string) error { return &ToolError{Code: "BAD_REQUEST", Message: message} }

func trim(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:max(0, limit-1)]) + "…"
}

// trimError is trim for error text built from upstream values. Its cut never
// splits a run of credential characters (letters, digits and "-._~+/="): it
// moves back to the run's start, so a credential an upstream echoed reaches
// the connection middleware whole, where it is redacted, or not at all.
func trimError(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	runes := []rune(s)
	cut := max(0, limit-1)
	if cut < len(runes) && credentialRune(runes[cut]) {
		for cut > 0 && credentialRune(runes[cut-1]) {
			cut--
		}
	}
	return string(runes[:cut]) + "…"
}

func credentialRune(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("-._~+/=", r)
}

// ErrorResult keeps trusted error codes separate from guest-controlled prose.
func ErrorResult(err error) *mcp.CallToolResult {
	code, message, suffix := "", err.Error(), ""
	var te *ToolError
	var ae *api.APIError
	var outcome *sandboxtools.OutcomeError
	var cliError *cerr.Error
	switch {
	case errors.As(err, &te):
		code, message = te.Code, te.Message
	case errors.As(err, &outcome):
		code, message = outcome.Code, outcome.Message
		switch {
		case outcome.Delivery == sandboxtools.NotDelivered && (code == "SERVICE_UNAVAILABLE" || code == "RATE_LIMITED" || code == "OVERLOADED"):
			if !strings.Contains(message, "Daytona is busy") {
				suffix = "; Daytona is busy; retry shortly"
			}
		case outcome.Status == 401:
			suffix = "; the credential was rejected; check your API key, reconnect OAuth, or run `daytona login`; mint a new sandbox token if using one"
		case outcome.Status == 403:
			suffix = "; the credential needs the permission or toolbox operation reported by the server"
		case outcome.Status == 404:
			suffix = "; call sandbox_list to see the sandboxes you can use"
		case code == "SANDBOX_WAKING":
			suffix = "; call the tool again"
		}
	case errors.Is(err, sandboxtools.ErrBodyLimit):
		code, message = "PAYLOAD_TOO_LARGE", "the response exceeds its size limit; request a smaller range"
	case errors.As(err, &ae):
		code, message, suffix = apiErrorText(ae)
	case errors.As(err, &cliError):
		switch cliError.Code {
		case cerr.ExitAuth:
			code = "UNAUTHORIZED"
		case cerr.ExitUsage:
			code = "BAD_REQUEST"
		case cerr.ExitNotFound:
			code = "NOT_FOUND"
		case cerr.ExitTimeout:
			code = "REQUEST_TIMEOUT"
		case cerr.ExitInterrupted:
			code = "REQUEST_CANCELLED"
		}
		if cliError.Hint != "" {
			hint, _, _ := strings.Cut(cliError.Hint, ", or run interactively")
			message += "; " + hint
		}
	}
	code = trimError(code, 128)
	message = trimError(message, ErrorBudget-utf8.RuneCountInString(code)-utf8.RuneCountInString(suffix)-2) + suffix
	text := message
	if code != "" {
		text = code + ": " + message
	}
	result := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: trimError(text, ErrorBudget)}}}
	if code != "" {
		result.Meta = mcp.Meta{"com.daytona/error_code": code}
	}
	return result
}

func boundedJSON[T any](out T) (*mcp.CallToolResult, T, error) {
	body, err := json.Marshal(out)
	if err != nil {
		var zero T
		return ErrorResult(err), zero, nil
	}
	if utf8.RuneCount(body) > JSONBudget {
		var zero T
		return ErrorResult(&ToolError{Code: "RESULT_TOO_LARGE", Message: "result exceeds the context budget; narrow the request"}), zero, nil
	}
	return nil, out, nil
}

func failure[T any](err error) (*mcp.CallToolResult, T, error) {
	var zero T
	return ErrorResult(err), zero, nil
}

func note(result *mcp.CallToolResult, message string) {
	if result.StructuredContent != nil && !result.IsError {
		body, err := json.Marshal(result.StructuredContent)
		if err != nil {
			*result = *ErrorResult(err)
			return
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			*result = *ErrorResult(err)
			return
		}
		existing := ""
		if raw, ok := fields["note"]; ok {
			if err := json.Unmarshal(raw, &existing); err != nil {
				*result = *ErrorResult(err)
				return
			}
		}
		encoded, err := json.Marshal(strings.TrimSpace(existing + " " + message))
		if err != nil {
			*result = *ErrorResult(err)
			return
		}
		fields["note"] = encoded
		body, err = json.Marshal(fields)
		if err != nil {
			*result = *ErrorResult(err)
			return
		}
		if utf8.RuneCount(body) > JSONBudget {
			*result = *ErrorResult(&ToolError{Code: "RESULT_TOO_LARGE", Message: "sandbox action completed but its result exceeds the context budget; inspect the sandbox before acting again"})
			return
		}
		result.StructuredContent = json.RawMessage(body)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(body)}}
		return
	}
	if len(result.Content) == 0 {
		return
	}
	if text, ok := result.Content[0].(*mcp.TextContent); ok {
		budget, cut := ResultBudget, trim
		if result.IsError {
			budget, cut = ErrorBudget, trimError
		}
		message = trim(message, 1024)
		text.Text = cut(text.Text, budget-utf8.RuneCountInString(message)-1) + "\n" + message
	}
}
