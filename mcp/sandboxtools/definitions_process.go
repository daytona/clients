// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func execDefinition() *toolDefinition {
	cwd := pathSchema()
	cwd.Description += " Omit for the working directory."
	return &toolDefinition{
		Name: "sandbox_exec",
		Description: "Run a command: bash (else sh) on Linux/macOS; PowerShell on Windows, possibly 5.1 " +
			"(chain with ; and if ($?), not &&). Returns output and process_id; timeout or cancellation " +
			"leaves the command running. Continue with sandbox_process_logs; find a lost ID with " +
			"sandbox_process_list. Start servers with background: true.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: jsonschema.Ptr(true), OpenWorldHint: jsonschema.Ptr(true),
		},
		InputSchema: inputSchema(map[string]*jsonschema.Schema{
			"command": {
				Type: "string", Description: "Shell command using the sandbox OS syntax.", MinLength: jsonschema.Ptr(1),
			},
			"cwd": cwd,
			"env": {
				Type: "object", Description: "Extra environment variables.", Default: json.RawMessage("{}"),
				AdditionalProperties: textSchema("Environment value."),
			},
			"wait_seconds": waitSchema("30"),
			"background":   flagSchema("Wait two seconds for early output or exit, then return; ignores wait_seconds."),
		}, "command"),
	}
}

func processListDefinition() *toolDefinition {
	state := enumSchema("all includes finished processes; running includes those still starting.", "all", "running")
	state.Default = json.RawMessage(`"all"`)
	return &toolDefinition{
		Name: "sandbox_process_list",
		Description: "List non-system processes, newest first, including finished commands by default. " +
			"Use after a timed-out sandbox_exec to avoid starting the same command twice. " +
			"An incomplete result may omit newer processes.",
		Annotations: readAnnotations(),
		InputSchema: inputSchema(map[string]*jsonschema.Schema{
			"state": state,
			"limit": {
				Type: "integer", Description: "Maximum records; fewer may fit the result budget.",
				Default: json.RawMessage("20"), Minimum: jsonschema.Ptr(1.0), Maximum: jsonschema.Ptr(100.0),
			},
			"cursor": textSchema("next_cursor from an earlier result; omit for the first page."),
		}),
		OutputSchema: outputSchema(map[string]*jsonschema.Schema{
			"processes": {
				Type: "array", Description: "Non-system processes, newest first.", MaxItems: jsonschema.Ptr(100),
				Items: outputSchema(map[string]*jsonschema.Schema{
					"process_id": textSchema("Process identifier."),
					"command":    {Type: "string", Description: "Command excerpt.", MaxLength: jsonschema.Ptr(200)},
					"status":     statusSchema(),
					"exit_code":  {Type: "integer", Description: "Exit code when available."},
					"started_at": {Type: "string", Description: "Start time when available.", Format: "date-time"},
					"name":       textSchema("Process name when assigned."),
				}, "process_id", "command", "status"),
			},
			"next_cursor": textSchema("Opaque cursor for the next page."),
			"incomplete":  {Type: "boolean", Description: "The daemon list exceeded the read budget."},
		}, "processes"),
	}
}

func processLogsDefinition() *toolDefinition {
	return &toolDefinition{
		Name: "sandbox_process_logs",
		Description: "Read command output, optionally waiting for exit. Returns status and cursors; use " +
			"next_cursor to continue, or omitted_cursor to recover output cut from the middle. " +
			"Older output may already have expired.",
		Annotations: readAnnotations(),
		InputSchema: inputSchema(map[string]*jsonschema.Schema{
			"process_id":   processIDSchema(),
			"cursor":       textSchema("Continue from next_cursor or omitted_cursor; omit for the beginning."),
			"wait_seconds": waitSchema("0"),
		}, "process_id"),
	}
}

func processKillDefinition() *toolDefinition {
	return &toolDefinition{
		Name: "sandbox_process_kill",
		Description: "Stop a process: TERM then KILL after 10 seconds, or force for immediate KILL. " +
			"Windows stops the process tree immediately either way. Code executions receive only an " +
			"interrupt, regardless of force. Reports the target's observed status, not a guarantee " +
			"that every descendant stopped. Already-exited targets succeed.",
		Annotations: writeAnnotations(true),
		InputSchema: inputSchema(map[string]*jsonschema.Schema{
			"process_id": processIDSchema(),
			"force":      flagSchema("Send KILL immediately; ignored for code executions and on Windows."),
		}, "process_id"),
		OutputSchema: outputSchema(map[string]*jsonschema.Schema{
			"process_id": textSchema("Process identifier."),
			"status":     statusSchema(),
			"exit_code":  {Type: "integer", Description: "Exit code when available."},
			"session_id": textSchema("Session to inspect if its execution is still running."),
			"note":       textSchema("Additional outcome or session guidance."),
		}, "status"),
	}
}
