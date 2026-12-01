// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
)

func readFileDefinition() *toolDefinition {
	return &toolDefinition{
		Name: "sandbox_read_file",
		Description: "Read text without line numbers, preserving line endings, or view PNG/JPEG/GIF/WebP " +
			"images up to 5 MiB. Text is capped at 2,000 lines or 36,000 characters; continue at next_offset. " +
			"Reading to offset is capped at 64 MiB. Other binary files are refused.",
		Annotations: readAnnotations(),
		InputSchema: inputSchema(map[string]*jsonschema.Schema{
			"path": pathSchema(),
			"offset": {
				Type: "integer", Description: "1-based starting line.",
				Default: json.RawMessage("1"), Minimum: jsonschema.Ptr(1.0),
			},
			"limit": {
				Type: "integer", Description: "Maximum lines to return.",
				Default: json.RawMessage("2000"), Minimum: jsonschema.Ptr(1.0), Maximum: jsonschema.Ptr(2000.0),
			},
		}, "path"),
	}
}

func writeFileDefinition() *toolDefinition {
	return &toolDefinition{
		Name: "sandbox_write_file",
		Description: "Create or overwrite a UTF-8 text file, creating parent directories. Uses atomic " +
			"replacement when supported, otherwise writes in place and reports the fallback. " +
			"Atomic replacement leaves hard links to the old content unchanged.",
		Annotations: writeAnnotations(true),
		InputSchema: inputSchema(map[string]*jsonschema.Schema{
			"path": pathSchema(),
			"content": {
				Type: "string", Description: "Complete file content, at most 1 MiB in UTF-8 bytes.",
				MaxLength: jsonschema.Ptr(1 << 20),
			},
		}, "path", "content"),
		OutputSchema: outputSchema(map[string]*jsonschema.Schema{
			"path":          textSchema("Absolute file path."),
			"bytes_written": countSchema("UTF-8 bytes written."),
			"atomic":        {Type: "boolean", Description: "The write used atomic replacement."},
			"note":          textSchema("Reports a non-atomic fallback when needed."),
		}, "path", "bytes_written"),
	}
}

func editFileDefinition() *toolDefinition {
	return &toolDefinition{
		Name: "sandbox_edit_file",
		Description: "Replace exact text in a UTF-8 file up to 1 MiB. Requires exactly one match unless " +
			"replace_all is true. Preserves other bytes and adapts LF text to CRLF files. " +
			"Concurrent changes between read and write are overwritten. Returns replacement count " +
			"and bounded context excerpts; uses sandbox_write_file's atomic fallback.",
		Annotations: writeAnnotations(false),
		InputSchema: inputSchema(map[string]*jsonschema.Schema{
			"path": pathSchema(),
			"old_text": {
				Type:        "string",
				Description: "Nonempty exact text; old_text and new_text together at most 1 MiB in UTF-8 bytes.",
				MinLength:   jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(1 << 20),
			},
			"new_text": {
				Type: "string", Description: "Replacement text; empty deletes matches. Shares the 1 MiB input limit.",
				MaxLength: jsonschema.Ptr(1 << 20),
			},
			"replace_all": flagSchema("Replace every match instead of requiring exactly one."),
		}, "path", "old_text", "new_text"),
		OutputSchema: outputSchema(map[string]*jsonschema.Schema{
			"path":         textSchema("Absolute file path."),
			"replacements": countSchema("Number of replacements written."),
			"excerpts": {
				Type: "array", Description: "Edited lines with three lines of context.", MaxItems: jsonschema.Ptr(10),
				Items: outputSchema(map[string]*jsonschema.Schema{
					"start_line": {
						Type: "integer", Description: "1-based excerpt start.", Minimum: jsonschema.Ptr(1.0),
					},
					"text": {Type: "string", Description: "Bounded context.", MaxLength: jsonschema.Ptr(2000)},
				}, "start_line", "text"),
			},
			"omitted_excerpts": countSchema("Excerpts left out of the result."),
			"atomic":           {Type: "boolean", Description: "The write used atomic replacement."},
			"note":             textSchema("Reports a non-atomic fallback when needed."),
		}, "path", "replacements"),
	}
}

func listFilesDefinition() *toolDefinition {
	path := pathSchema()
	path.Description += " Omit for the working directory."
	return &toolDefinition{
		Name: "sandbox_list_files",
		Description: "List files, including hidden entries. Without path, shows the working directory. " +
			"Returns at most 500 entries, shallowest first; narrow path or depth for omitted entries. " +
			"Falls back to a shallower listing when recursive access fails.",
		Annotations: readAnnotations(),
		InputSchema: inputSchema(map[string]*jsonschema.Schema{
			"path": path,
			"depth": {
				Type: "integer", Description: "Directory levels to list.",
				Default: json.RawMessage("1"), Minimum: jsonschema.Ptr(1.0), Maximum: jsonschema.Ptr(3.0),
			},
		}),
		OutputSchema: outputSchema(map[string]*jsonschema.Schema{
			"path": textSchema("Absolute directory path."),
			"entries": {
				Type: "array", Description: "Entries relative to path.", MaxItems: jsonschema.Ptr(500),
				Items: outputSchema(map[string]*jsonschema.Schema{
					"path":        textSchema("Relative entry path."),
					"type":        enumSchema("Entry kind.", "directory", "file", "symlink"),
					"size":        countSchema("Entry size in bytes."),
					"modified_at": {Type: "string", Description: "Modification time.", Format: "date-time"},
				}, "path", "type", "size", "modified_at"),
			},
			"truncated":       {Type: "boolean", Description: "Entries were omitted or depth reduced."},
			"omitted_entries": countSchema("Entries left out of the result."),
			"note":            textSchema("Reason for a reduced depth or listing."),
		}, "path", "entries"),
	}
}
