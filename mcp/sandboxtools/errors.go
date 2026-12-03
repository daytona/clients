// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
)

type daemonError struct {
	Status               int    `json:"-"`
	Code                 string `json:"code"`
	Message              string `json:"message"`
	Source               string `json:"source"`
	TraceID              string `json:"trace_id"`
	FirstAvailableCursor string `json:"firstAvailableCursor"`
	size                 int    // bytes of the error body read
	// outsideToolbox marks a refusal from in front of the toolbox, which
	// sandbox_exec, sending its command in the body, gets past.
	outsideToolbox bool
}

func (e *daemonError) Error() string { return e.displayCode() + ": " + e.Message }

func (e *daemonError) displayCode() string {
	if e.Code == "" || (e.Source != "" && e.Source != "DAYTONA_DAEMON") {
		return genericCode(e.Status)
	}
	if len(e.Code) > 128 {
		return genericCode(e.Status)
	}
	return e.Code
}

func readDaemonError(resp *http.Response) error {
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return &localError{"INVALID_RESPONSE", "the daemon returned a redirect; redirects are not followed"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, jsonLimit+1))
	if err != nil || len(data) > jsonLimit {
		return &localError{"PAYLOAD_TOO_LARGE", "the daemon error body exceeds its limit or could not be read"}
	}
	failure := daemonError{Status: resp.StatusCode, size: len(data)}
	media, _, mediaErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaErr == nil && strings.EqualFold(media, "application/json") {
		scanner := newJSONScanner(strings.NewReader(string(data)))
		raw, scanErr := scanner.value(jsonLimit)
		if scanErr == nil && scanner.finish() == nil {
			if decodeErr := json.Unmarshal(raw, &failure); decodeErr != nil {
				failure = daemonError{Status: resp.StatusCode, size: len(data)}
			}
		}
	}
	switch {
	case failure.Code == "" && resp.StatusCode == http.StatusForbidden:
		// A toolbox refusal carries a Daytona error. A 403 without one came
		// from something in front of the toolbox; a web firewall, for one,
		// refuses some file names in a request's path argument.
		failure.Message = "HTTP 403 with no Daytona error: something in front of the sandbox refused the request, " +
			"such as a web firewall that refuses some file and directory names"
		failure.outsideToolbox = true
	case failure.Message == "":
		failure.Message = http.StatusText(resp.StatusCode)
	}
	if traceID := resp.Header.Get("x-daytona-trace-id"); traceID != "" {
		failure.TraceID = traceID
	}
	return &failure
}

type localError struct{ code, message string }

func (e *localError) Error() string { return e.code + ": " + e.message }

func (c *call) failure(err error) Result {
	var outcome *OutcomeError
	var guest *daemonError
	var local *localError
	switch {
	case errors.As(err, &outcome):
		result := toolError(outcome.Code, outcome.Message+" "+outcomeHint(outcome, c.delivered))
		result.Outcome = outcome
		return result
	case errors.As(err, &local):
		if c.delivered {
			return toolError(local.code, strings.TrimSuffix(local.message, ".")+". "+mutationCheckHint)
		}
		return toolError(local.code, local.message)
	case errors.As(err, &guest):
		return c.guestFailure(guest)
	case errors.Is(err, ErrBodyLimit):
		if c.delivered {
			return toolError("PAYLOAD_TOO_LARGE", "the daemon response exceeds its size limit. "+mutationCheckHint)
		}
		return toolError("PAYLOAD_TOO_LARGE", "the daemon response exceeds its size limit; request a smaller range")
	case errors.Is(err, context.DeadlineExceeded):
		if c.delivered {
			return toolError("REQUEST_TIMEOUT", "the call deadline was reached; "+mutationCheckHint)
		}
		return toolError("REQUEST_TIMEOUT", "the call deadline was reached; call the tool again")
	case errors.Is(err, context.Canceled):
		return toolError("REQUEST_CANCELLED", "the call was cancelled")
	default:
		message := "could not read the daemon response: " + clipError(err.Error(), 2000)
		if c.delivered {
			message += " " + mutationCheckHint
		}
		return toolError("INVALID_RESPONSE", message)
	}
}

// guestFailure reports an error answer from the daemon or from what is in
// front of it.
func (c *call) guestFailure(guest *daemonError) Result {
	if guest.Status == http.StatusNotFound && guest.Code == "NOT_FOUND" && guest.Message == "route not found" {
		return toolError("OLDER_DAEMON", "this sandbox runs an older daemon; "+olderDaemonHint(c.env.OS))
	}
	message := clipError(guest.Message, 9000)
	if trace := clipError(guest.TraceID, 256); trace != "" {
		message += " (trace " + trace + ")"
	}
	if guest.outsideToolbox && c.env.Grant.Exec {
		message += "; reach that path with sandbox_exec instead (for a file, cat to read it, a heredoc to write it)"
	}
	return guestError(guest.displayCode(), message)
}

func olderDaemonHint(os OS) string {
	switch os {
	case OSLinux:
		return "restart it (POST /sandboxes/{id}/restart) if it is persistent, otherwise create a new one"
	case OSWindows, OSMacOS, OSUnknown:
		return "create a new sandbox"
	default:
		return "create a new sandbox"
	}
}

const mutationCheckHint = "The request may have reached the sandbox; " +
	"check sandbox_process_list or re-read the file before calling again."

func outcomeHint(outcome *OutcomeError, delivered bool) string {
	if delivered {
		return mutationCheckHint
	}
	switch outcome.Code {
	case "UNAUTHORIZED":
		return "The credential was rejected; mint a new sandbox token."
	case "SANDBOX_NOT_RUNNING":
		return "Ask the sandbox's owner to resume or recreate it."
	case "SANDBOX_WAKING":
		if outcome.Delivery == NotDelivered {
			return "Call the tool again."
		}
	case "SERVICE_UNAVAILABLE", "RATE_LIMITED", "OVERLOADED":
		if outcome.Delivery == NotDelivered {
			return "Daytona is busy; retry shortly."
		}
	}
	return ""
}

func genericCode(status int) string {
	codes := map[int]string{
		400: "BAD_REQUEST", 401: "UNAUTHORIZED", 403: "FORBIDDEN", 404: "NOT_FOUND",
		405: "METHOD_NOT_ALLOWED", 408: "REQUEST_TIMEOUT", 409: "CONFLICT", 410: "GONE",
		413: "PAYLOAD_TOO_LARGE", 415: "UNSUPPORTED_MEDIA_TYPE", 422: "UNPROCESSABLE_ENTITY",
		429: "TOO_MANY_REQUESTS", 500: "INTERNAL_SERVER_ERROR", 502: "BAD_GATEWAY", 503: "SERVICE_UNAVAILABLE",
	}
	if code, ok := codes[status]; ok {
		return code
	}
	return fmt.Sprintf("HTTP_%d", status)
}
