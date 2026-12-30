// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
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
	// region is sent as x-daytona-region: the region of the reservation the
	// call names, when the router cannot find it (routeReservation).
	region string
	// routeNote is set when routeReservation could not name the region.
	routeNote string
	// retryKey is the key of a sandbox create or fork as the caller would
	// send it back: the body's idempotency_key, else the generated header
	// key. bodyKey says which.
	retryKey string
	bodyKey  bool
	// sent: the request headers reached the connection, so the API may
	// have acted on the request.
	sent bool
}

func (call *apiRequest) send(ctx context.Context) (*http.Response, error) {
	if err := call.client.BaseURLError(); err != nil {
		return nil, err
	}
	if err := call.client.CheckCredential(); err != nil {
		return nil, err
	}
	base, err := url.Parse(strings.TrimRight(call.client.BaseURL, "/"))
	if err != nil || !base.IsAbs() || base.Host == "" || base.RawQuery != "" || base.Fragment != "" || base.User != nil {
		return nil, invalid("the configured API base URL is invalid")
	}
	var wrote atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteHeaders: func() { wrote.Store(true) },
	})
	req, err := http.NewRequestWithContext(traced, call.op.Method, strings.TrimRight(call.client.BaseURL, "/")+call.params.path, bytes.NewReader(call.body))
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
			if parameter.Required && call.idempotencyKey == "" {
				// A body key must agree with the header when both are sent.
				if call.bodyKey {
					call.idempotencyKey = call.retryKey
				} else {
					call.idempotencyKey = uuid.NewString()
				}
			}
		default:
			if parameter.Required {
				return nil, invalid("operation has an unsupported required header")
			}
		}
	}
	if call.idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", call.idempotencyKey)
	}
	if call.region != "" {
		req.Header.Set("X-Daytona-Region", call.region)
	}
	// The underlying transport retains authentication/relay behavior, but the
	// HTTP wrapper follows no redirect and performs no implicit write replay.
	client := *call.client.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(req)
	call.sent = call.sent || wrote.Load()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &toolError{Code: "CONNECTION_ERROR", Message: "API request failed; check connectivity; " + mayHaveWritten}
	}
	return response, nil
}

// maxIdempotencyKeyLen is the longest idempotency key the API accepts.
const maxIdempotencyKeyLen = 256

// assignCreateKey gives a sandbox create or fork a fresh Idempotency-Key, not
// derived from the name, unless the body brings its own idempotency_key: a
// region group refuses a create without a key, and repeating the call with
// the key a failure names reaches the same operation.
func (call *apiRequest) assignCreateKey() error {
	if call.op.Policy != "create" && call.op.Policy != "fork" {
		return nil
	}
	body, err := objectBody(call.body)
	if err != nil {
		return err
	}
	if raw, exists := body["idempotency_key"]; exists && string(raw) != "null" {
		var key string
		if json.Unmarshal(raw, &key) != nil {
			return invalid("idempotency_key must be a string")
		}
		if strings.TrimSpace(key) == "" {
			return invalid("idempotency_key must not be blank; omit it to use a generated key")
		}
		if key != strings.TrimSpace(key) || api.CredentialProblem(key) != "" || len(key) > maxIdempotencyKeyLen {
			return invalid("idempotency_key must be 1 to 256 printable ASCII characters without surrounding spaces")
		}
		call.retryKey, call.bodyKey = key, true
		return nil
	}
	call.idempotencyKey = uuid.NewString()
	call.retryKey = call.idempotencyKey
	return nil
}

// fallbackKey is the key of the create resent without the default lifetime.
// The platform binds a key to one request, so the changed request needs
// another key; deriving it from the first keeps a repeat of the whole call,
// which is refused and falls back again, on the same sandbox.
func fallbackKey(key string) string {
	derived := key + ":project-lifetime"
	if len(derived) <= maxIdempotencyKeyLen {
		return derived
	}
	sum := sha256.Sum256([]byte(key))
	return "project-lifetime:sha256:" + hex.EncodeToString(sum[:])
}

// retryKeyHint names the key to repeat a sandbox create or fork with when it
// may have taken effect: anything but a 4xx refusal (a 408 included) once
// sent.
func (call *apiRequest) retryKeyHint(err error) string {
	var ae *api.APIError
	if call.retryKey == "" || !call.sent || (errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout) {
		return ""
	}
	return "the sandbox may have been created: repeat the call with the same request and body idempotency_key " + strconv.Quote(call.retryKey) + " to get it instead of a second one"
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
