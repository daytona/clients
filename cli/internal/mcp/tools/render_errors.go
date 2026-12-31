// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/api"
)

// apiErrorText keeps the actionable hint and trace separate from a possibly
// oversized upstream message so trimming never removes the recovery guidance.
func apiErrorText(ae *api.APIError) (code, message, suffix string) {
	code, message = ae.Code, ae.Message
	if message == "" {
		message = http.StatusText(ae.Status)
		if message == "" {
			message = "HTTP " + strconv.Itoa(ae.Status)
		}
	}
	if code == "" {
		code = strings.ToUpper(strings.ReplaceAll(http.StatusText(ae.Status), " ", "_"))
		// An unknown status, or a status text that is no identifier, keeps a
		// stable code, as the API tools give it.
		if code == "" || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
			code = "HTTP_" + strconv.Itoa(ae.Status)
		}
	}
	switch {
	case ae.Code == "LIMIT_EXCEEDED":
		limit, _ := ae.Body["limit"].(string)
		if limit != "" && !strings.Contains(message, limit) {
			message = trimError(limit, 128) + ": " + message
		}
		switch {
		case limit == "max_images" || limit == "images_per_organization":
			suffix = "; delete unused images or ask an organization admin to raise the limit"
		case strings.Contains(strings.ToLower(limit+" "+ae.Message), "sandbox"):
			suffix = "; delete unused sandboxes (sandbox_list, sandbox_delete) or ask an organization admin to raise the limit"
		default:
			suffix = "; ask an organization admin to raise the limit"
		}
	case ae.Code == "IMAGE_TOO_LARGE":
		for _, field := range []string{"bytes", "max_bytes"} {
			if size, ok := ae.Body[field].(float64); ok && size >= 0 {
				suffix += fmt.Sprintf("; %s=%.0f", field, size)
			}
		}
		suffix += "; use a smaller image"
	case ae.Code == "OVERLOADED" || ae.Code == "RATE_LIMITED" || ae.Code == "SERVICE_UNAVAILABLE" || ae.Status == http.StatusTooManyRequests:
		retry := ae.RetryAfter
		if seconds, ok := ae.Body["retry_after_seconds"].(float64); ok && seconds >= 0 {
			retry = strconv.FormatFloat(seconds, 'f', -1, 64)
		}
		message = "Daytona is busy; retry shortly"
		if seconds, err := strconv.ParseFloat(retry, 64); err == nil && seconds >= 0 && !math.IsInf(seconds, 0) {
			message = "Daytona is busy; retry after " + trimError(retry, 128) + " seconds"
		} else if date, err := http.ParseTime(retry); err == nil {
			message = fmt.Sprintf("Daytona is busy; retry after %.0f seconds", max(0, time.Until(date).Seconds()))
		}
	case ae.Status == 401:
		message = "the credential was rejected; check your API key, reconnect OAuth, or run `daytona login` for a CLI sign-in"
	case ae.Status == 403:
		if permission, ok := ae.Body["permission"].(string); ok && !strings.Contains(message, permission) {
			message = trimError(permission, 256) + ": " + message
		}
		suffix = "; the credential needs the permission reported by the server"
	case ae.Status == 404 && missingSandbox(ae):
		id := strings.Split(strings.TrimPrefix(ae.Path, "/sandboxes/"), "/")[0]
		message = "sandbox " + trimError(id, 256) + ": " + message
		suffix = "; call sandbox_list to see the sandboxes you can use"
	case ae.Status == 412:
		message = "the resource changed since you read it; read it again and use the new etag"
	case ae.Status == 428:
		message = "pass if_match"
	case ae.Status == 409 && ae.Method == http.MethodDelete && ae.Code == "SANDBOX_TRANSITION_IN_PROGRESS":
		suffix = "; retry the delete later"
	}
	if ae.TraceID != "" {
		suffix += " (trace " + trimError(ae.TraceID, 256) + ")"
	}
	return code, message, suffix
}

// missingSandbox reports whether a 404 is about the sandbox itself: the API's
// generic NOT_FOUND on one of the sandbox's own routes. Another resource's
// answer (SNAPSHOT_NOT_FOUND and the like), the collection routes under
// /sandboxes/ and a port's routes are not.
func missingSandbox(ae *api.APIError) bool {
	if ae.Code != "" && ae.Code != "NOT_FOUND" {
		return false
	}
	id, rest, _ := strings.Cut(strings.TrimPrefix(ae.Path, "/sandboxes/"), "/")
	if !strings.HasPrefix(ae.Path, "/sandboxes/") || id == "" {
		return false
	}
	switch id {
	case "batch-wait", "from-snapshot", "macos", "search", "windows":
		return false
	}
	return !strings.HasPrefix(rest, "ports/")
}
