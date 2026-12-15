// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type toolError struct{ Code, Message string }

func (e *toolError) Error() string     { return e.Message }
func (e *toolError) ErrorCode() string { return e.Code }
func invalid(message string) error     { return &toolError{Code: "BAD_REQUEST", Message: message} }

// mayHaveWritten is the advice of a failure after which a write may have
// taken effect; a create's retry hint replaces it.
const mayHaveWritten = "a write may have taken effect, so read the resource before trying again"

// hintedError carries a hint the tool result gives in place of the wrapped
// error's mayHaveWritten advice, or after its message, which is shortened
// first so the hint is never cut.
type hintedError struct {
	err  error
	hint string
}

func (e *hintedError) Error() string { return e.err.Error() }
func (e *hintedError) Unwrap() error { return e.err }

type upstreamFailure struct {
	apiError   *api.APIError
	retryAfter string
	limit      string
	permission string
}

func (e *upstreamFailure) Error() string { return e.apiError.Error() }
func (e *upstreamFailure) Unwrap() error { return e.apiError }

func upstreamError(resp *http.Response, call apiRequest) error {
	ae := &api.APIError{Status: resp.StatusCode, Method: call.op.Method, Path: call.params.path,
		TraceID: clip(scrubUpstream(resp, resp.Header.Get("x-daytona-trace-id")), 256)}
	failure := &upstreamFailure{apiError: ae, retryAfter: clip(scrubUpstream(resp, resp.Header.Get("Retry-After")), 64)}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		ae.Message = "the API error response could not be read within the size limit"
		return failure
	}
	if err := checkJSONDepth(data); err != nil {
		ae.Message = "the API error response was nested too deeply"
		return failure
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if strings.EqualFold(media, "application/json") {
		var envelope struct {
			Code       string          `json:"code"`
			Message    string          `json:"message"`
			Source     string          `json:"source"`
			TraceID    string          `json:"trace_id"`
			RetryAfter json.RawMessage `json:"retry_after_seconds"`
			Limit      json.RawMessage `json:"limit"`
			Permission string          `json:"permission"`
		}
		if json.Unmarshal(data, &envelope) == nil {
			ae.Code, ae.Message, ae.Source = clip(scrubUpstream(resp, envelope.Code), 128),
				scrubUpstream(resp, envelope.Message), scrubUpstream(resp, envelope.Source)
			if ae.TraceID == "" {
				ae.TraceID = clip(scrubUpstream(resp, envelope.TraceID), 256)
			}
			if text, _, err := scalar(envelope.RetryAfter); err == nil {
				if seconds, err := strconv.ParseFloat(text, 64); err == nil && seconds >= 0 && !math.IsInf(seconds, 0) {
					failure.retryAfter = clip(scrubUpstream(resp, text), 64)
				}
			}
			if text, _, err := scalar(envelope.Limit); err == nil {
				failure.limit = scrubUpstream(resp, text)
			}
			failure.permission = clip(scrubUpstream(resp, envelope.Permission), 128)
		}
	}
	if ae.Message == "" {
		ae.Message = http.StatusText(resp.StatusCode)
	}
	return failure
}

func errorResult(err error) *mcp.CallToolResult {
	return scrubbedErrorResult(err, func(text string) string { return text })
}

// scrubbedErrorResult is errorResult with scrub applied to the error's text
// before it is shortened, so a cut cannot keep part of a credential that scrub
// would remove.
func scrubbedErrorResult(err error, scrub func(string) string) *mcp.CallToolResult {
	code, message, trace := "", "the API operation failed", ""
	upstreamText := false
	var ae *api.APIError
	var coded interface{ ErrorCode() string }
	switch {
	case errors.Is(err, context.Canceled):
		code, message = "REQUEST_CANCELLED", "the call was cancelled; "+mayHaveWritten
	case errors.Is(err, context.DeadlineExceeded):
		code, message = "REQUEST_TIMEOUT", "the call timed out; "+mayHaveWritten
	case errors.As(err, &ae):
		upstreamText = true
		code, message, trace = ae.Code, ae.Message, ae.TraceID
		if code == "" {
			code = strings.ToUpper(strings.ReplaceAll(http.StatusText(ae.Status), " ", "_"))
			if code == "" || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
				code = "HTTP_" + strconv.Itoa(ae.Status)
			}
		}
		var upstream *upstreamFailure
		errors.As(err, &upstream)
		switch {
		case ae.Status == 401:
			message = "the credential was rejected; check that the API key is valid, reconnect OAuth, or run `daytona login` for a CLI sign-in"
		case ae.Status == 403 && upstream != nil && upstream.permission != "":
			message += "; the credential needs the " + upstream.permission + " permission"
		case ae.Status == 403:
			message += "; the credential needs the permission reported by the server"
		case ae.Status == 404 && strings.HasPrefix(ae.Path, "/sandboxes/"):
			message += "; call sandbox_list to see the sandboxes you can use"
		case ae.Status == 412:
			message = "the resource changed since you read it; read it again and use the new etag"
		case ae.Status == 428:
			message = "pass if_match"
		case ae.Code == "LIMIT_EXCEEDED":
			switch {
			case upstream != nil && (upstream.limit == "max_images" || upstream.limit == "images_per_organization"):
				message += "; delete unused images or ask an organization admin to raise the limit"
			case strings.Contains(ae.Path, "/sandboxes"):
				message += "; delete unused sandboxes (sandbox_list, sandbox_delete) or ask an organization admin to raise the limit"
			default:
				message += "; ask an organization admin to raise the limit"
			}
		case ae.Code == "IMAGE_TOO_LARGE":
			message += "; use a smaller image"
		case ae.Code == "OVERLOADED" || ae.Code == "RATE_LIMITED" || ae.Code == "SERVICE_UNAVAILABLE" || ae.Status == 429:
			message = "Daytona is busy; retry shortly"
			if upstream != nil && upstream.retryAfter != "" {
				if n, err := strconv.ParseFloat(upstream.retryAfter, 64); err == nil && n >= 0 && !math.IsInf(n, 0) {
					message = "Daytona is busy; retry after " + upstream.retryAfter + " seconds"
				} else if date, err := http.ParseTime(upstream.retryAfter); err == nil {
					message = fmt.Sprintf("Daytona is busy; retry after %.0f seconds", max(0, time.Until(date).Seconds()))
				}
			}
		case ae.Status == 409 && ae.Method == http.MethodDelete && ae.Code == "SANDBOX_TRANSITION_IN_PROGRESS":
			message += "; retry the delete later"
		}
	case errors.As(err, &coded):
		code, message = coded.ErrorCode(), err.Error()
	}
	hint := ""
	var hinted *hintedError
	if errors.As(err, &hinted) {
		// Only the SDK's own advice is replaced; an API message is never
		// rewritten, whatever it says.
		if !upstreamText && strings.HasSuffix(message, mayHaveWritten) {
			message = strings.TrimSuffix(message, mayHaveWritten) + hinted.hint
		} else {
			hint = hinted.hint
		}
	}
	if code == "" {
		code = "INTERNAL_SERVER_ERROR" // The shared tool contract's code for a call the server could not complete.
	}
	code, message, trace, hint = scrub(code), scrub(message), scrub(trace), scrub(hint)
	code, trace = clip(code, 128), clip(trace, 256)
	budget := 10000 - utf8.RuneCountInString(code) - utf8.RuneCountInString(trace) - 20
	if hint != "" {
		// Clip the upstream message, never the hint: it carries the key.
		message = clip(message, budget-utf8.RuneCountInString(hint)-2) + "; " + hint
	} else {
		message = clip(message, budget)
	}
	if trace != "" {
		message += " (trace " + trace + ")"
	}
	return &mcp.CallToolResult{
		IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: code + ": " + message}},
		Meta: mcp.Meta{"com.daytona/error_code": code},
	}
}

func failure[T any](err error) (*mcp.CallToolResult, T, error) {
	var zero T
	return errorResult(err), zero, nil
}

func clip(text string, count int) string {
	if utf8.RuneCountInString(text) <= count {
		return text
	}
	return string([]rune(text)[:max(0, count)])
}
