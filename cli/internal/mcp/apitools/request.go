// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/google/uuid"
)

type apiRequest struct {
	op             apiindex.Operation
	params         parameters
	body           json.RawMessage
	ifMatch        string
	client         *api.Client
	notes          []string
	defaultTTL     bool
	defaultAction  bool
	idempotencyKey string
}

func (call *apiRequest) send(ctx context.Context) (*http.Response, error) {
	if err := call.client.CheckCredential(); err != nil {
		return nil, err
	}
	base, err := url.Parse(strings.TrimRight(call.client.BaseURL, "/"))
	if err != nil || !base.IsAbs() || base.Host == "" || base.RawQuery != "" || base.Fragment != "" || base.User != nil {
		return nil, invalid("the configured API base URL is invalid")
	}
	req, err := http.NewRequestWithContext(ctx, call.op.Method, strings.TrimRight(call.client.BaseURL, "/")+call.params.path, bytes.NewReader(call.body))
	if err != nil {
		return nil, invalid("could not expand the operation path")
	}
	// Compare the escaped path, not Path (which net/url decodes). In particular,
	// an encoded slash must remain a single parameter, never a new route.
	if req.URL.Scheme != base.Scheme || req.URL.Host != base.Host ||
		req.URL.EscapedPath() != strings.TrimRight(base.EscapedPath(), "/")+call.params.path ||
		req.URL.RawQuery != "" || req.URL.Fragment != "" {
		return nil, invalid("path does not match the operation template")
	}
	req.URL.RawQuery = call.params.query.Encode()
	req.Header.Set("Accept", "application/json")
	if len(call.body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if call.client.Credential != "" {
		req.Header.Set("Authorization", "Bearer "+call.client.Credential)
		creds.ObserveToken(ctx, call.client.Credential)
	}
	call.client.SetIdentityHeaders(req)
	for _, parameter := range call.op.Parameters {
		if parameter.In != "header" {
			continue
		}
		switch strings.ToLower(parameter.Name) {
		case "if-match":
			if call.ifMatch != "" {
				if api.CredentialProblem(call.ifMatch) != "" {
					return nil, invalid("if_match must be printable ASCII")
				}
				req.Header.Set("If-Match", call.ifMatch)
			} else if parameter.Required {
				return nil, &toolError{Code: "IF_MATCH_REQUIRED", Message: "pass if_match"}
			}
		case "idempotency-key":
			if parameter.Required {
				if call.idempotencyKey == "" {
					call.idempotencyKey = uuid.NewString()
				}
				req.Header.Set("Idempotency-Key", call.idempotencyKey)
			}
		default:
			if parameter.Required {
				return nil, invalid("operation has an unsupported required header")
			}
		}
	}
	// The underlying transport retains authentication/relay behavior, but the
	// HTTP wrapper follows no redirect and performs no implicit write replay.
	client := *call.client.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &toolError{Code: "CONNECTION_ERROR", Message: "API request failed; check connectivity. A write may have taken effect; read the resource before trying again."}
	}
	return response, nil
}

func (call *apiRequest) clampWaits(ctx context.Context) error {
	deadline, _ := ctx.Deadline()
	remaining := max(time.Duration(0), time.Until(deadline)-5*time.Second)
	millis := max(int64(1), remaining.Milliseconds())
	for _, p := range call.op.Parameters {
		if p.In == "query" && p.Name == "timeout_ms" {
			text := call.params.query.Get("timeout_ms")
			if text == "" && call.params.query.Get("wait") == "" && call.params.query.Get("wait_exact") == "" {
				continue
			}
			limit, err := strconv.ParseInt(text, 10, 64)
			if text != "" && (err != nil || limit < 0) {
				return invalid("timeout_ms must be a non-negative integer")
			}
			if text == "" || limit > millis {
				call.params.query.Set("timeout_ms", strconv.FormatInt(millis, 10))
				call.notes = append(call.notes, "timeout_ms was bounded by the call's remaining wait budget")
			}
		}
	}
	if len(call.body) == 0 || call.op.Policy != "create" {
		return nil
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(call.body, &body); err != nil {
		return invalid("a sandbox create body must be an object")
	}
	if raw, exists := body["wait_seconds"]; exists && string(raw) != "null" {
		var seconds int64
		if json.Unmarshal(raw, &seconds) != nil {
			return invalid("wait_seconds must be an integer")
		}
		if seconds > int64(remaining/time.Second) {
			body["wait_seconds"] = json.RawMessage(strconv.FormatInt(int64(remaining/time.Second), 10))
			call.notes = append(call.notes, "wait_seconds was bounded by the call's remaining wait budget")
		}
	} else {
		// The API defaults to a short hold. Explicit zero avoids that hold
		// exceeding a nearly exhausted call budget.
		body["wait_seconds"] = json.RawMessage(strconv.FormatInt(min(int64(3), int64(remaining/time.Second)), 10))
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	call.body = encoded
	return nil
}
