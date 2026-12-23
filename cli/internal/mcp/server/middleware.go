// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/tools"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const ConfigurationErrorCode = sandboxtools.ConfigurationErrorCode

func connectionMiddleware(opts Options, runtime *tools.Runtime, configError string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if configError != "" {
				return nil, &jsonrpc.Error{Code: ConfigurationErrorCode, Message: configError}
			}
			identity := opts.UserAgent
			if opts.ClientName != "" {
				identity = opts.ClientName + "/" + opts.ClientVersion
			}
			if infoReq, ok := req.(interface{ ClientInfo() *mcp.Implementation }); ok {
				if info := infoReq.ClientInfo(); info != nil {
					identity = info.Name + "/" + info.Version
				}
			}
			if initialize, ok := req.(*mcp.InitializeRequest); ok && initialize.Params != nil && initialize.Params.ClientInfo != nil {
				identity = initialize.Params.ClientInfo.Name + "/" + initialize.Params.ClientInfo.Version
			}
			if extra := req.GetExtra(); identity == "" && extra != nil {
				identity = extra.Header.Get("User-Agent")
			}
			ctx = creds.WithClientIdentity(ctx, identity)
			// Every credential this request uses is recorded here, so error
			// text from upstream cannot carry one back to the client.
			ctx = creds.WithTokenRedaction(ctx, "")
			instructions := Instructions
			if opts.NoAPI {
				instructions = instructionsWithoutAPI
			}
			if opts.Sandbox != "" && (method == "initialize" || method == "server/discover") {
				resolveCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				defer cancel()
				resolved, err := runtime.Resolve(resolveCtx, opts.Sandbox)
				if err != nil {
					// Only the API's answer about the sandbox (not found, or not
					// readable here) points at the project; any other failure,
					// such as a rejected credential, a refused credential
					// exchange or an unreachable API, is reported as it is.
					message := fmt.Sprintf("sandbox %s could not be resolved: %v", opts.Sandbox, err)
					var apiErr *api.APIError
					var refused *creds.ExchangeRefusal
					if errors.As(err, &apiErr) && !errors.As(err, &refused) &&
						(apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusForbidden) {
						project := opts.Project
						if project.ID == "" {
							project = opts.Credentials.Project()
						}
						hint := "add project=<project id> to the URL"
						if opts.Transport == Stdio {
							hint = "pass --project <project id>"
						}
						where := ""
						if project.ID != "" {
							where = fmt.Sprintf(" in project %s (%s)", project.Name, project.ID)
						}
						failure := "could not be resolved"
						if apiErr.Status == http.StatusNotFound {
							failure = "was not found"
						}
						message = fmt.Sprintf("sandbox %s %s%s; if it is in another project, %s: %v", opts.Sandbox, failure, where, hint, err)
					}
					return nil, &jsonrpc.Error{Code: ConfigurationErrorCode, Message: creds.RedactTokens(ctx, message)}
				}
				os := sandboxtools.OSUnknown
				switch resolved.Detail.Class {
				case "linux", "gpu":
					os = sandboxtools.OSLinux
				case "windows":
					os = sandboxtools.OSWindows
				case "macos":
					os = sandboxtools.OSMacOS
				}
				activity := sandboxtools.ActivityUnknown
				if os == sandboxtools.OSMacOS {
					activity = sandboxtools.ActivityCalls
				}
				instructions = sandboxtools.Instructions(sandboxtools.InstructionInputs{
					OS: os, Tools: sandboxtools.ToolsBoth, Workdir: true, Activity: activity, Links: true})
			}
			result, err := next(ctx, method, req)
			// A failed request can carry a typed nil result (the SDK answers
			// an unknown tool so), so every result is checked for nil.
			if list, ok := result.(*mcp.ListToolsResult); ok && list != nil && err == nil {
				result = discoveryTools(list)
			}
			if call, ok := result.(*mcp.CallToolResult); ok && call != nil {
				// Successful results too: a proxy that echoed its bearer, or a
				// file that holds the caller's key, never puts it in the
				// model's transcript.
				RedactResult(ctx, call)
				if call.IsError && opts.Sandbox != "" {
					result = tools.OneSandboxResult(call)
				}
			}
			if instructions != "" && err == nil {
				switch answer := result.(type) {
				case *mcp.InitializeResult:
					if answer != nil {
						answer.Instructions = instructions
					}
				case *mcp.DiscoverResult:
					if answer != nil {
						answer.Instructions = instructions
					}
				}
			}
			return result, err
		}
	}
}

// RedactResult removes this request's credentials (those recorded with
// creds.WithTokenRedaction and creds.ObserveToken) from a tool result: its
// text, its structured content and its error-code metadata. An image, audio
// or embedded binary block that holds one is replaced by a note. The Daytona MCP
// and the Sandbox MCP apply it to every tool result, successful or failed.
func RedactResult(ctx context.Context, call *mcp.CallToolResult) {
	redactContent(ctx, call)
	if code, ok := call.Meta[errorCodeMeta].(string); ok {
		if redacted := creds.RedactTokens(ctx, code); redacted != code {
			// A copy: the result's metadata map may be shared.
			meta := maps.Clone(call.Meta)
			meta[errorCodeMeta] = redacted
			call.Meta = meta
		}
	}
}

const errorCodeMeta = "com.daytona/error_code"

// redactContent scrubs a tool result's text and structured content. The
// structured content is scrubbed as decoded JSON values, so a credential
// matches however the JSON escapes it.
func redactContent(ctx context.Context, call *mcp.CallToolResult) {
	// The SDK's text copy of a typed result is the structured content's JSON,
	// byte for byte; it takes the scrubbed JSON, so no escape form survives.
	var original, scrubbedJSON []byte
	if call.StructuredContent != nil {
		raw, err := json.Marshal(call.StructuredContent)
		if err == nil {
			// json.Number keeps every number as written, large integers included.
			decoder := json.NewDecoder(strings.NewReader(string(raw)))
			decoder.UseNumber()
			var value any
			if decoder.Decode(&value) != nil {
				withholdResult(call)
				return
			}
			scrubbed, changed, withheld := scrubValue(ctx, value)
			if withheld {
				withholdResult(call)
				return
			}
			if changed {
				if scrubbedJSON, err = json.Marshal(scrubbed); err != nil {
					withholdResult(call)
					return
				}
				original, call.StructuredContent = raw, scrubbed
			}
		}
	}
	// Blocks are never edited: the slice and the blocks it points to may be
	// shared with another result. A changed block is a copy, and a binary
	// block that holds a credential is replaced, since its bytes cannot be
	// scrubbed without corrupting them.
	var kept []mcp.Content
	for i, content := range call.Content {
		replacement := redactBlock(ctx, content, original, scrubbedJSON)
		if replacement != content && kept == nil {
			kept = slices.Clone(call.Content[:i])
		}
		if kept != nil {
			kept = append(kept, replacement)
		}
	}
	if kept != nil {
		call.Content = kept
	}
}

// redactBlock returns content itself when it holds no credential of the
// request, else a scrubbed copy or a note that stands in for it.
func redactBlock(ctx context.Context, content mcp.Content, original, scrubbedJSON []byte) mcp.Content {
	switch block := content.(type) {
	case *mcp.TextContent:
		text := creds.RedactTokens(ctx, block.Text)
		if scrubbedJSON != nil && block.Text == string(original) {
			text = string(scrubbedJSON)
		}
		if text != block.Text {
			scrubbed := *block
			scrubbed.Text = text
			return &scrubbed
		}
	case *mcp.ImageContent:
		if creds.HoldsToken(ctx, block.Data) {
			return withheldContent("image")
		}
	case *mcp.AudioContent:
		if creds.HoldsToken(ctx, block.Data) {
			return withheldContent("audio")
		}
	case *mcp.EmbeddedResource:
		resource := block.Resource
		if resource == nil {
			break
		}
		if creds.HoldsToken(ctx, resource.Blob) || creds.RedactTokens(ctx, resource.URI) != resource.URI {
			return withheldContent("resource")
		}
		if text := creds.RedactTokens(ctx, resource.Text); text != resource.Text {
			scrubbedResource := *resource
			scrubbedResource.Text = text
			scrubbed := *block
			scrubbed.Resource = &scrubbedResource
			return &scrubbed
		}
	case *mcp.ResourceLink:
		scrubbed := *block
		changed := false
		for _, field := range []*string{&scrubbed.URI, &scrubbed.Name, &scrubbed.Title, &scrubbed.Description} {
			if redacted := creds.RedactTokens(ctx, *field); redacted != *field {
				*field, changed = redacted, true
			}
		}
		if changed {
			return &scrubbed
		}
	}
	return content
}

// withheldContent stands in for a binary content block that holds a
// credential of the request.
func withheldContent(kind string) *mcp.TextContent {
	return &mcp.TextContent{Text: "The " + kind + " content contained a credential and was withheld."}
}

// withholdResult replaces a result whose credential cannot be scrubbed, such
// as one written as a JSON number, rather than return it unscrubbed.
func withholdResult(call *mcp.CallToolResult) {
	call.StructuredContent = nil
	call.IsError = true
	call.Content = []mcp.Content{&mcp.TextContent{Text: "The tool result contained a credential and was withheld."}}
}

// scrubValue redacts this request's credentials from every string and object
// key of a decoded JSON value. It reports whether anything changed, and
// withheld when a credential cannot be replaced: inside a number, or in two
// keys that would collide.
func scrubValue(ctx context.Context, value any) (scrubbed any, changed, withheld bool) {
	switch v := value.(type) {
	case string:
		redacted := creds.RedactTokens(ctx, v)
		return redacted, redacted != v, false
	case json.Number:
		return v, false, creds.RedactTokens(ctx, string(v)) != string(v)
	case []any:
		for i, item := range v {
			scrubbedItem, itemChanged, itemWithheld := scrubValue(ctx, item)
			if itemWithheld {
				return nil, false, true
			}
			if itemChanged {
				v[i], changed = scrubbedItem, true
			}
		}
		return v, changed, false
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			scrubbedItem, itemChanged, itemWithheld := scrubValue(ctx, item)
			if itemWithheld {
				return nil, false, true
			}
			redactedKey := creds.RedactTokens(ctx, key)
			if _, taken := out[redactedKey]; taken {
				return nil, false, true
			}
			out[redactedKey] = scrubbedItem
			changed = changed || itemChanged || redactedKey != key
		}
		return out, changed, false
	default:
		return value, false, false
	}
}
