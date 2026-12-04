// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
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
// encoding/json decodes only 5 into an int field. It takes any spelling of an
// integer that fits in an int64, read exactly from its digits, and refuses a
// fraction however small, which the schema check, reading float64s, may round
// away.
type wholeNumber int64

func (n *wholeNumber) UnmarshalJSON(data []byte) error {
	text := string(data)
	if text == "null" {
		return nil
	}
	value, ok := exactInteger(text)
	if !ok {
		return fmt.Errorf("%.40s is not an integer this tool takes", text)
	}
	*n = wholeNumber(value)
	return nil
}

// exactInteger reads a JSON number as an int64 when its value is an integer
// in range, whatever its spelling: 5, 5.0, 0.5e1 and 50e-1 are all 5.
func exactInteger(text string) (int64, bool) {
	sign := ""
	if strings.HasPrefix(text, "-") {
		sign, text = "-", text[1:]
	}
	mantissa, exponent := text, "0"
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		mantissa, exponent = text[:i], text[i+1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	nonZero := func(r rune) bool { return r != '0' }
	digits := whole + fraction
	first := strings.IndexFunc(digits, nonZero)
	if first < 0 {
		return 0, true
	}
	significant := digits[first : strings.LastIndexFunc(digits, nonZero)+1]
	shift, err := strconv.ParseInt(exponent, 10, 64)
	if err != nil {
		return 0, false
	}
	// The integer's digits, from the first nonzero one, are those before the
	// decimal point once the exponent has moved it. It is an integer when
	// every significant digit is among them, and fits in an int64 only with
	// at most 19 of them.
	length := int64(len(whole)-first) + shift
	if length < int64(len(significant)) || length > 19 {
		return 0, false
	}
	zeros := strings.Repeat("0", 19)[:length-int64(len(significant))]
	value, err := strconv.ParseInt(sign+significant+zeros, 10, 64)
	return value, err == nil
}
