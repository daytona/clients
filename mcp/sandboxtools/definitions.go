// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type toolDefinition struct {
	Name, Description         string
	InputSchema, OutputSchema *jsonschema.Schema
	Annotations               *mcp.ToolAnnotations
}

// Definitions returns independent tool definitions. withSandbox adds a required
// sandbox identifier before each tool's own inputs.
func Definitions(withSandbox bool) []*mcp.Tool {
	definitions := []*toolDefinition{
		execDefinition(),
		processListDefinition(),
		processLogsDefinition(),
		processKillDefinition(),
		readFileDefinition(),
		writeFileDefinition(),
		editFileDefinition(),
		listFilesDefinition(),
	}
	tools := make([]*mcp.Tool, 0, len(definitions))
	for _, spec := range definitions {
		if withSandbox {
			schema := spec.InputSchema
			schema.Properties["sandbox"] = &jsonschema.Schema{
				Type: "string", Description: "Sandbox ID.", MinLength: jsonschema.Ptr(1),
			}
			schema.Required = append([]string{"sandbox"}, schema.Required...)
			schema.PropertyOrder = append([]string{"sandbox"}, schema.PropertyOrder...)
		}
		tool := &mcp.Tool{
			Name: spec.Name, Description: spec.Description, InputSchema: spec.InputSchema,
			Annotations: spec.Annotations, Meta: mcp.Meta{"anthropic/maxResultSizeChars": 80000},
		}
		if spec.OutputSchema != nil {
			tool.OutputSchema = spec.OutputSchema
		}
		tools = append(tools, tool)
	}
	return tools
}

// ToolNeeds returns the operation groups required by a known tool. Unknown names
// require no group; callers must reject unknown tools before authorization.
func ToolNeeds(name string) Grant {
	switch name {
	case "sandbox_exec", "sandbox_process_list", "sandbox_process_logs", "sandbox_process_kill":
		return Grant{Exec: true}
	case "sandbox_read_file", "sandbox_write_file", "sandbox_edit_file", "sandbox_list_files":
		return Grant{FS: true}
	default:
		return Grant{}
	}
}
