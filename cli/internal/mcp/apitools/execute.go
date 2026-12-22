// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (e executor) read(ctx context.Context, _ *mcp.CallToolRequest, in ReadInput) (*mcp.CallToolResult, Response, error) {
	return e.execute(ctx, executionInput{ReadInput: in, class: "read"})
}

func (e executor) write(ctx context.Context, _ *mcp.CallToolRequest, in WriteInput) (*mcp.CallToolResult, Response, error) {
	return e.execute(ctx, executionInput{ReadInput: ReadInput{Operation: in.Operation,
		PathParams: in.PathParams, QueryParams: in.QueryParams}, write: in, class: "write"})
}

type executionInput struct {
	ReadInput
	write WriteInput
	class string
}

func (e executor) lookup(in executionInput) (apiindex.Operation, error) {
	if refusal := apiindex.Refusal(in.Operation); refusal != "" {
		return apiindex.Operation{}, &toolError{Code: "UNSUPPORTED_OPERATION", Message: refusal}
	}
	for _, op := range e.operations {
		if op.ID != in.Operation || !e.allowed(op) {
			continue
		}
		if op.Class != in.class {
			return apiindex.Operation{}, invalid("this operation requires daytona_api_" + op.Class)
		}
		if op.Class == "write" && !e.deps.WritesEnabled() {
			return apiindex.Operation{}, &toolError{Code: "FORBIDDEN", Message: "enable api_writes to use daytona_api_write"}
		}
		return op, nil
	}
	return apiindex.Operation{}, invalid("operation is not in this credential's reviewed index; use daytona_api_search")
}

func (e executor) prepare(ctx context.Context, in executionInput) (apiRequest, error) {
	if len(in.write.Body) > 4<<20 {
		return apiRequest{}, &toolError{Code: "PAYLOAD_TOO_LARGE", Message: "request body exceeds 4 MiB"}
	}
	op, err := e.lookup(in)
	if err != nil {
		return apiRequest{}, err
	}
	if op.RequestBodyRequired && len(in.write.Body) == 0 {
		return apiRequest{}, invalid("body is required for this operation")
	}
	params, err := parseParameters(op, in.ReadInput)
	if err != nil {
		return apiRequest{}, err
	}
	call := apiRequest{op: op, params: params, body: in.write.Body, ifMatch: in.write.IfMatch}
	// These refusals happen before resolving a client or reading limits.
	if err := e.checkValues(call); err != nil {
		return apiRequest{}, err
	}
	// Sandbox parameter names come from the template, not from model input.
	// A sandbox-looking value on another route can never choose a region.
	if strings.HasPrefix(op.Path, "/sandboxes/{sandbox_id}") {
		id, _, err := scalar(in.PathParams["sandbox_id"])
		if err != nil {
			return apiRequest{}, err
		}
		resolved, err := e.deps.Resolve(ctx, id)
		if err != nil {
			return apiRequest{}, err
		}
		if op.ID == "start_sandbox" {
			if err := e.checkStart(ctx, resolved); err != nil {
				return apiRequest{}, err
			}
		}
		call.client = resolved.Client
	} else {
		call.client, err = e.deps.API(ctx)
		if err != nil {
			return apiRequest{}, err
		}
	}
	if err := e.defaults(ctx, &call); err != nil {
		return apiRequest{}, err
	}
	if err := call.assignCreateKey(); err != nil {
		return apiRequest{}, err
	}
	return call, nil
}

func (e executor) execute(ctx context.Context, in executionInput) (result *mcp.CallToolResult, response Response, resultErr error) {
	ctx = creds.WithTokenRedaction(ctx, "")
	defer func() {
		if result != nil {
			for _, content := range result.Content {
				if text, ok := content.(*mcp.TextContent); ok {
					text.Text = creds.RedactTokens(ctx, text.Text)
				}
			}
			if code, ok := result.Meta["com.daytona/error_code"].(string); ok {
				result.Meta["com.daytona/error_code"] = creds.RedactTokens(ctx, code)
			}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	fail := func(err error) (*mcp.CallToolResult, Response, error) {
		return scrubbedErrorResult(err, func(text string) string { return creds.RedactTokens(ctx, text) }), Response{}, nil
	}
	call, err := e.prepare(ctx, in)
	if err != nil {
		return fail(err)
	}
	out, err := call.run(ctx)
	if err != nil {
		var ae *api.APIError
		// A definitive 400 has not created anything. Never replay on a
		// timeout, connection failure, 5xx or unreadable response.
		if call.defaultTTL && errors.As(err, &ae) && ae.Status == http.StatusBadRequest && strings.Contains(ae.Message, "timeout_seconds") {
			if err := call.removeDefaultLifetime(); err != nil {
				return fail(err)
			}
			out, err = call.run(ctx)
		}
		if err != nil {
			if hint := call.retryKeyHint(err); hint != "" {
				err = &hintedError{err: err, hint: hint}
			} else if hint := e.alternativeHint(call.op, err); hint != "" {
				err = &hintedError{err: err, hint: hint}
			}
			return fail(err)
		}
	}
	out.Notes = append(out.Notes, call.notes...)
	out, err = fitResponse(out)
	if err != nil {
		return fail(err)
	}
	return nil, out, nil
}

// alternativeHint names the operation to call instead when a deployment
// serves only one of a deprecated operation and its replacement: a deprecated
// list answers 410 where search serves it, and search answers 501 or 404
// where it is not enabled.
func (e executor) alternativeHint(op apiindex.Operation, err error) string {
	var ae *api.APIError
	if !errors.As(err, &ae) {
		return ""
	}
	if ae.Status == http.StatusGone {
		if replacement := e.replacement(op); replacement != "" {
			return "this deployment no longer serves " + op.ID + "; use " + replacement + " instead"
		}
		return ""
	}
	notServed := ae.Status == http.StatusNotImplemented && ae.Code == api.CodeSearchNotConfigured ||
		// Without a path parameter, a 404 is a missing route, not a missing resource.
		ae.Status == http.StatusNotFound && !strings.Contains(op.Path, "{")
	if old := e.replaced(op); notServed && len(old) > 0 {
		return "this deployment does not serve " + op.ID + "; use " + old[0].ID + " instead"
	}
	return ""
}

func (call *apiRequest) run(ctx context.Context) (Response, error) {
	if err := call.clampWaits(ctx); err != nil {
		return Response{}, err
	}
	resp, err := call.send(ctx)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, upstreamError(resp, *call)
	}
	return readResponse(resp, call.op)
}
