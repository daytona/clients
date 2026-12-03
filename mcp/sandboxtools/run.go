// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrMissingHandler prevents a partially implemented tool contract being served.
var ErrMissingHandler = errors.New("tool definition has no handler")

// Register checks all eight implementations before registering any definition.
// handler is the server's resolver/response-lifecycle adapter; it calls Run.
func Register(server *mcp.Server, handler mcp.ToolHandler, withSandbox bool) error {
	definitions := Definitions(withSandbox)
	if err := validateHandlers(definitions); err != nil {
		return err
	}
	if _, err := inputSchemas(); err != nil {
		return err
	}
	for _, definition := range definitions {
		server.AddTool(definition, handler)
	}
	return nil
}

func validateHandlers(definitions []*mcp.Tool) error {
	for _, definition := range definitions {
		if handlers[definition.Name] == nil {
			return fmt.Errorf("%s: %w", definition.Name, ErrMissingHandler)
		}
	}
	return nil
}

// Run executes a tool under the caller's deadline. args excludes sandbox.
// The explicit parameters preserve the agreed server integration API.
func Run(ctx context.Context, st *State, env Env, tool string, args json.RawMessage,
	progress ProgressFunc,
) (result Result) {
	c := &call{state: st, env: env, progress: progress}
	if !env.CredentialExpiry.IsZero() {
		ctx = context.WithValue(ctx, credentialExpiryKey{}, env.CredentialExpiry)
	}
	defer func() {
		if recover() != nil {
			result = toolError("INTERNAL_SERVER_ERROR", "the tool could not complete")
		}
		result.Delivered = c.delivered
	}()
	if err := ctx.Err(); err != nil {
		return c.failure(err)
	}
	handler, ok := handlers[tool]
	if !ok {
		return toolError("INTERNAL_SERVER_ERROR", "tool implementation is unavailable")
	}
	need := ToolNeeds(tool)
	if need.Exec && !env.Grant.Exec {
		return toolError("FORBIDDEN", "this tool requires toolbox:exec")
	}
	if need.FS && !env.Grant.FS {
		return toolError("FORBIDDEN", "this tool requires toolbox:fs")
	}
	raw := args
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := validateInput(tool, raw); err != nil {
		var local *localError
		if errors.As(err, &local) {
			return toolError(local.code, clipError(local.message, 2000))
		}
		return toolError("BAD_REQUEST", clipError(err.Error(), 2000))
	}
	return handler(ctx, c, raw)
}

var inputSchemas = sync.OnceValues(func() (map[string]*jsonschema.Resolved, error) {
	schemas := make(map[string]*jsonschema.Resolved)
	for _, tool := range Definitions(false) {
		schema, ok := tool.InputSchema.(*jsonschema.Schema)
		if !ok {
			return nil, fmt.Errorf("%s: %w", tool.Name, errSchemaType)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", tool.Name, err)
		}
		schemas[tool.Name] = resolved
	}
	return schemas, nil
})

var errSchemaType = errors.New("tool input schema must be a typed JSON schema")

// inputValueLimit bounds the JSON values a call's arguments may hold. The
// schema check decodes them into maps and slices, which for 4 MiB of tiny
// values holds about 20 times the bytes; a tool input holds a few hundred
// values at most.
const inputValueLimit = 1 << 14

func validateInput(tool string, raw json.RawMessage) error {
	if len(raw) > 4<<20 {
		return &localError{"BAD_REQUEST", "arguments exceed 4 MiB"}
	}
	scanner := newJSONScanner(bytes.NewReader(raw))
	scanner.maxValues = inputValueLimit
	if _, err := scanner.value(4 << 20); err != nil {
		if errors.Is(err, errJSONValueCount) {
			return &localError{"BAD_REQUEST", fmt.Sprintf("arguments hold more than %d JSON values", inputValueLimit)}
		}
		return fmt.Errorf("arguments: %w", err)
	}
	if err := scanner.finish(); err != nil {
		return fmt.Errorf("arguments: %w", err)
	}
	var value map[string]any // JSON Schema boundary; handlers decode into owned input structs.
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("arguments must be an object: %w", err)
	}
	if value == nil {
		return &localError{"BAD_REQUEST", "arguments must be an object"}
	}
	schemas, err := inputSchemas()
	if err != nil {
		return err
	}
	if schema, ok := schemas[tool]; ok {
		if validationErr := schema.Validate(value); validationErr != nil {
			return fmt.Errorf("arguments: %w", validationErr)
		}
	}
	return nil
}

// decodeArgs decodes validated arguments into a handler's input struct; a
// failure is the caller's, never the daemon's.
func decodeArgs(raw json.RawMessage, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return &localError{"BAD_REQUEST", "decode arguments: " + err.Error()}
	}
	return nil
}

// wholeNumber is an integer input. The input schemas count every number with
// no fraction as an integer, as JSON Schema does (5, 5.0, 5e0), while
// encoding/json decodes only 5 into an int field. A form other than plain
// digits is taken only below 2^53, where a float64 holds it exactly.
type wholeNumber int64

func (n *wholeNumber) UnmarshalJSON(data []byte) error {
	text := string(data)
	if text == "null" {
		return nil
	}
	if whole, err := strconv.ParseInt(text, 10, 64); err == nil {
		*n = wholeNumber(whole)
		return nil
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || number != math.Trunc(number) || math.Abs(number) >= 1<<53 {
		return fmt.Errorf("%s is not an integer this tool takes", text)
	}
	*n = wholeNumber(number)
	return nil
}
