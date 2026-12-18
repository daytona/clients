// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func inputSchema(properties map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object", Properties: properties, Required: required,
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

func outputSchema(properties map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: properties, Required: required}
}

func textSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: description}
}

func enumSchema(description string, values ...string) *jsonschema.Schema {
	// JSON Schema uses JSON values for enum members, even for string-only enums.
	enum := make([]any, len(values))
	for i, value := range values {
		enum[i] = value
	}
	return &jsonschema.Schema{Type: "string", Description: description, Enum: enum}
}

func flagSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "boolean", Description: description, Default: json.RawMessage("false")}
}

func countSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "integer", Description: description, Minimum: jsonschema.Ptr(0.0)}
}

// pathSchema has no pattern: parsePath refuses control, format and line-break
// characters, and a pattern for them needs \p{…} classes that some JSON Schema
// validators can't compile.
func pathSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "string",
		Description: "Absolute path or relative to the working directory; " +
			"no control, format or line-break characters. " +
			"Linux uses image WORKDIR, else user home; WORKDIR / and /root count as unset; " +
			"HOME without WORKDIR is used. macOS uses user home; Windows uses the daemon's working directory.",
		MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(4096),
	}
}

func processIDSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "string", Description: "Process ID or name; neither '.' nor '..'.",
		MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(128),
		Pattern: `^[A-Za-z0-9._-]+$`, Not: &jsonschema.Schema{Enum: []any{".", ".."}},
	}
}

func waitSchema(defaultValue string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "integer", Description: "Seconds to wait, capped by the call deadline; 0 returns immediately.",
		Default: json.RawMessage(defaultValue), Minimum: jsonschema.Ptr(0.0), Maximum: jsonschema.Ptr(600.0),
	}
}

func statusSchema() *jsonschema.Schema {
	return enumSchema("Observed process status.",
		"starting", "running", "exited", "signaled", "timed_out", "lost", "failed")
}

func readAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		ReadOnlyHint: true, DestructiveHint: jsonschema.Ptr(false),
		IdempotentHint: true, OpenWorldHint: jsonschema.Ptr(false),
	}
}

func writeAnnotations(idempotent bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		DestructiveHint: jsonschema.Ptr(true), IdempotentHint: idempotent,
		OpenWorldHint: jsonschema.Ptr(false),
	}
}
