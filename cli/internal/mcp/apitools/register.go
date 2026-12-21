// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type SearchInput struct {
	Query string `json:"query" jsonschema:"Workload operation to find."`
	Limit int    `json:"limit,omitempty" jsonschema:"Result count (1-10, default 5)."`
}

type ReadInput struct {
	Operation   string                     `json:"operation" jsonschema:"ID from daytona_api_search."`
	PathParams  map[string]json.RawMessage `json:"path_params,omitempty" jsonschema:"Path values (scalars)."`
	QueryParams map[string]json.RawMessage `json:"query_params,omitempty" jsonschema:"Query values (scalars or arrays)."`
}

type WriteInput struct {
	Operation   string                     `json:"operation" jsonschema:"ID from daytona_api_search."`
	PathParams  map[string]json.RawMessage `json:"path_params,omitempty" jsonschema:"Path values (scalars)."`
	QueryParams map[string]json.RawMessage `json:"query_params,omitempty" jsonschema:"Query values (scalars or arrays)."`
	Body        json.RawMessage            `json:"body,omitempty" jsonschema:"JSON body. Environment values reach the model; use named project secrets for credentials."`
	IfMatch     string                     `json:"if_match,omitempty" jsonschema:"ETag from an earlier read; required for conditional writes."`
}

// Register adds the read-only discovery and execution tools, and adds the
// destructive write tool only for a connection that explicitly enables writes.
func Register(s *mcp.Server, deps Deps) {
	e := executor{deps: deps, operations: apiindex.Operations()}
	register(s, tool("daytona_api_search",
		"Find workload operations and schemas. Writes need api_writes. Dedicated sandbox tools cover lists/deletes; credentials, secret values and purchases are excluded.", true), e.search)
	register(s, tool("daytona_api_read",
		"Read an operation from daytona_api_search. Returns filtered JSON, etag and next_cursor; follow that cursor to continue.", true), e.read)
	if deps.WritesEnabled() {
		register(s, tool("daytona_api_write",
			"Run a write from daytona_api_search. May delete resources, expose ports, change secret bindings or revoke links. Creates get cleanup defaults. Cannot buy Mac reservations, but a running or paused macOS sandbox keeps its auto-renewing one renewing. Read first for if_match.", false), e.write)
	}
}

func tool(name, description string, read bool) *mcp.Tool {
	// A write is open-world as well as destructive: it can import an image from
	// any registry, mint preview links and make ports public.
	destructive, open := !read, !read
	return &mcp.Tool{Name: name, Description: description,
		Meta: mcp.Meta{"anthropic/maxResultSizeChars": 80000},
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: read, DestructiveHint: &destructive,
			IdempotentHint: false, OpenWorldHint: &open}}
}

// register derives both schemas from the wire types. RawMessage fields describe
// arbitrary JSON rather than the byte slice used to retain it without coercion.
func register[In, Out any](s *mcp.Server, t *mcp.Tool, h mcp.ToolHandlerFor[In, Out]) {
	in, inErr := jsonschema.For[In](nil)
	out, outErr := jsonschema.For[Out](nil)
	if inErr != nil || outErr != nil {
		// Only a programming error in a tool's static type can reach this path.
		// Keep the server usable and report it as a tool error, never panic.
		t.InputSchema = &jsonschema.Schema{Type: "object"}
		mcp.AddTool(s, t, func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error) {
			return failure[Out](&toolError{Code: "INTERNAL_SERVER_ERROR", Message: "tool schema could not be built"})
		})
		return
	}
	switch t.Name {
	case "daytona_api_search":
		in.Properties["query"].MinLength, in.Properties["query"].MaxLength = new(1), new(256)
		in.Properties["limit"].Minimum, in.Properties["limit"].Maximum = new(float64(1)), new(float64(10))
		in.Properties["limit"].Default = []byte("5")
		operation := out.Properties["operations"].Items
		operation.Properties["request_body"] = &jsonschema.Schema{}
		operation.Properties["parameters"].Items.Properties["schema"] = &jsonschema.Schema{}
	case "daytona_api_read", "daytona_api_write":
		in.Properties["operation"].MinLength = new(1)
		in.Properties["path_params"].AdditionalProperties = &jsonschema.Schema{Types: []string{"string", "number", "boolean"}}
		in.Properties["query_params"].AdditionalProperties = &jsonschema.Schema{AnyOf: []*jsonschema.Schema{
			{Types: []string{"string", "number", "boolean"}},
			{Type: "array", Items: &jsonschema.Schema{Types: []string{"string", "number", "boolean"}}},
		}}
		if body := in.Properties["body"]; body != nil {
			in.Properties["body"] = &jsonschema.Schema{Description: body.Description}
		}
		out.Properties["body"] = &jsonschema.Schema{}
	}
	t.InputSchema, t.OutputSchema = in, out
	mcp.AddTool(s, t, h)
}
