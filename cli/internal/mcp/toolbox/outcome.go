// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type replayBody struct {
	io.Reader
	io.Closer
}

func classify(ctx context.Context, resp *http.Response, limit int64) (*http.Response, error) {
	if resp.StatusCode < 400 {
		resp.Body = sandboxtools.LimitBody(resp.Body, limit)
		return resp, nil
	}
	// Error inspection is bounded independently of large file/log route limits.
	prefix, err := io.ReadAll(io.LimitReader(resp.Body, min(limit, (64<<10)-1)+1))
	if err != nil {
		resp.Body.Close()
		return nil, err
	}
	if int64(len(prefix)) > limit {
		resp.Body.Close()
		return nil, sandboxtools.ErrBodyLimit
	}
	var envelope struct {
		Source            string   `json:"source"`
		Code              string   `json:"code"`
		Message           string   `json:"message"`
		TraceID           string   `json:"trace_id"`
		RetryAfterSeconds *float64 `json:"retry_after_seconds"`
	}
	media, _, mediaErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	parsed := mediaErr == nil && strings.EqualFold(media, "application/json") && json.Unmarshal(prefix, &envelope) == nil
	delivery := sandboxtools.DeliveryUnknown
	outcome := parsed && envelope.Source == "DAYTONA_PROXY"
	if outcome {
		switch {
		case resp.StatusCode == 401, resp.StatusCode == 403:
			delivery = sandboxtools.NotDelivered
		case resp.StatusCode == 409 && (envelope.Code == "SANDBOX_NOT_RUNNING" || envelope.Code == "SANDBOX_START_FAILED"):
			delivery = sandboxtools.NotDelivered
		case resp.StatusCode == 503 && envelope.Code == "SANDBOX_WAKING":
			delivery = sandboxtools.NotDelivered
		case resp.StatusCode == 404 && envelope.Code == "NOT_FOUND":
			delivery = sandboxtools.NotDelivered
		case resp.StatusCode == 429 && envelope.Code == "RATE_LIMITED":
			delivery = sandboxtools.NotDelivered
		}
	}
	if parsed && envelope.Source == "DAYTONA_API" && envelope.Code == "RATE_LIMITED" && resp.StatusCode == 429 {
		outcome, delivery = true, sandboxtools.NotDelivered
	}
	if outcome {
		resp.Body.Close()
		if envelope.Message == "" {
			envelope.Message = http.StatusText(resp.StatusCode)
		}
		if delivery == sandboxtools.NotDelivered &&
			(envelope.Code == "RATE_LIMITED" || envelope.Code == "OVERLOADED" || envelope.Code == "SERVICE_UNAVAILABLE") {
			retry := resp.Header.Get("Retry-After")
			if envelope.RetryAfterSeconds != nil && *envelope.RetryAfterSeconds >= 0 {
				retry = strconv.FormatFloat(*envelope.RetryAfterSeconds, 'f', -1, 64)
			}
			envelope.Message = "Daytona is busy; retry shortly"
			if seconds, err := strconv.ParseFloat(retry, 64); err == nil && seconds >= 0 && !math.IsInf(seconds, 0) {
				envelope.Message = "Daytona is busy; retry after " + strconv.FormatFloat(seconds, 'f', -1, 64) + " seconds"
			} else if date, err := http.ParseTime(retry); err == nil {
				envelope.Message = "Daytona is busy; retry after " + strconv.FormatFloat(max(0, time.Until(date).Seconds()), 'f', 0, 64) + " seconds"
			}
		}
		trace := resp.Header.Get("X-Daytona-Trace-Id")
		if trace == "" {
			trace = envelope.TraceID
		}
		trace = creds.RedactTokens(ctx, trace)
		envelope.Message = creds.RedactTokens(ctx, envelope.Message)
		envelope.Code = creds.RedactTokens(ctx, envelope.Code)
		traceRunes := []rune(trace)
		if len(traceRunes) > 256 {
			trace = string(traceRunes[:256])
		}
		message := []rune(envelope.Message)
		if len(message) > 8500 {
			envelope.Message = string(message[:8500]) + "…"
		}
		if trace != "" && !strings.Contains(envelope.Message, "(trace ") {
			envelope.Message += " (trace " + trace + ")"
		}
		return nil, &sandboxtools.OutcomeError{Status: resp.StatusCode, Code: envelope.Code, Message: envelope.Message, Delivery: delivery}
	}
	resp.Body = sandboxtools.LimitBody(&replayBody{Reader: io.MultiReader(bytes.NewReader(prefix), resp.Body), Closer: resp.Body}, limit)
	return resp, nil
}
