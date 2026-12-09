// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// linkPathPattern refuses the characters validLinkPath refuses (control and
// format characters, line and paragraph separators), as the shared tools'
// path pattern does.
const linkPathPattern = "^[^\\p{Cc}\\p{Cf}\u2028\u2029]+$"

// sandboxStatuses are the API's sandbox statuses, the values sandbox_list
// filters on. The SDKs' public states (such as "error") are not among them.
var sandboxStatuses = []gen.SandboxStatus{
	gen.SandboxStatusQueued, gen.SandboxStatusPending, gen.SandboxStatusAssigned, gen.SandboxStatusBooting,
	gen.SandboxStatusRunning, gen.SandboxStatusPausing, gen.SandboxStatusPaused, gen.SandboxStatusStopping,
	gen.SandboxStatusStopped, gen.SandboxStatusDeleting, gen.SandboxStatusDeleted, gen.SandboxStatusFailed,
	gen.SandboxStatusLost,
}

func annotations(read, destructive, idempotent bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: read, DestructiveHint: &destructive,
		IdempotentHint: idempotent, OpenWorldHint: new(bool)}
}

func definition(name, description string) *mcp.Tool {
	return &mcp.Tool{Name: name, Description: description,
		Meta:        mcp.Meta{"anthropic/maxResultSizeChars": 80000},
		Annotations: annotations(false, false, false)}
}

// add derives typed schemas, then applies the same documented limits enforced
// by the handler. The SDK validates both arguments and structured outputs.
func add[In, Out any](s *mcp.Server, t *mcp.Tool, handler mcp.ToolHandlerFor[In, Out], fixed bool) error {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		return err
	}
	if property, ok := schema.Properties["sandbox"]; ok {
		if fixed {
			delete(schema.Properties, "sandbox")
		} else {
			schema.Required = append(schema.Required, "sandbox")
			property.MinLength = jsonschema.Ptr(1)
		}
	}
	for key, property := range schema.Properties {
		switch key {
		case "limit":
			property.Minimum = jsonschema.Ptr(1.0)
			if t.Name == "sandbox_list" {
				property.Maximum = jsonschema.Ptr(50.0)
				property.Default = []byte("20")
			}
		case "idle_timeout_seconds", "lifetime_seconds":
			property.Minimum = jsonschema.Ptr(0.0)
		case "expires_in_seconds":
			property.Minimum = jsonschema.Ptr(60.0)
			maximum := float64(86400)
			if t.Name == "sandbox_upload_url" {
				maximum = 3600
			}
			property.Maximum = &maximum
		case "port":
			property.Minimum, property.Maximum = jsonschema.Ptr(1.0), jsonschema.Ptr(65535.0)
		case "path":
			property.MinLength, property.MaxLength = jsonschema.Ptr(1), jsonschema.Ptr(4096)
			property.Pattern = linkPathPattern
		case "labels":
			if t.Name == "sandbox_create" {
				property.MaxProperties = jsonschema.Ptr(99)
			}
		case "status":
			// The filter names the API's statuses, so a model need not guess
			// them, and stays open: a newer status still reaches the API.
			if t.Name == "sandbox_list" {
				names := make([]string, len(sandboxStatuses))
				for i, status := range sandboxStatuses {
					names[i] = string(status)
				}
				property.Description = "API statuses, such as " + strings.Join(names, ", ") + "; default excludes deleted."
			}
		}
	}
	t.InputSchema = schema
	output, err := jsonschema.For[Out](nil)
	if err != nil {
		return err
	}
	t.OutputSchema = output
	mcp.AddTool(s, t, handler)
	return nil
}

func RegisterProject(s *mcp.Server, r *Runtime) error {
	if r.Workdirs == nil {
		return invalid("project tools require a working-directory cache")
	}
	if r.Sandbox == "" {
		if err := registerSandboxes(s, r); err != nil {
			return err
		}
	}
	return registerLinks(s, r)
}
