// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestContractInputSchemasEnforceBounds(t *testing.T) {
	tests := []struct {
		tool, input string
		valid       bool
	}{
		{"sandbox_exec", `{"command":"echo ok"}`, true},
		{"sandbox_exec", `{"command":"x","wait_seconds":0,"background":true,"env":{"KEY":"value"}}`, true},
		{"sandbox_exec", `{"command":"x","wait_seconds":600}`, true},
		{"sandbox_exec", `{"command":"x","wait_seconds":601}`, false},
		{"sandbox_exec", `{"command":"x","wait_seconds":0.5}`, false},
		{"sandbox_exec", `{"command":"x","wait_seconds":-1}`, false},
		{"sandbox_exec", `{"command":"x","env":{"KEY":42}}`, false},
		{"sandbox_exec", `{}`, false},
		{"sandbox_exec", `{"command":""}`, false},
		{"sandbox_exec", `{"command":"x","unknown":true}`, false},
		{"sandbox_process_list", `{}`, true},
		{"sandbox_process_list", `{"state":"running","limit":100}`, true},
		{"sandbox_process_list", `{"state":"terminal"}`, false},
		{"sandbox_process_list", `{"limit":0}`, false},
		{"sandbox_process_list", `{"limit":101}`, false},
		{"sandbox_process_logs", `{"process_id":"safe_1-2.3","wait_seconds":600}`, true},
		{"sandbox_process_logs", `{"process_id":"."}`, false},
		{"sandbox_process_logs", `{"process_id":".."}`, false},
		{"sandbox_process_logs", `{"process_id":"x/y"}`, false},
		{"sandbox_process_logs", `{"process_id":"` + strings.Repeat("a", 128) + `"}`, true},
		{"sandbox_process_logs", `{"process_id":"` + strings.Repeat("a", 129) + `"}`, false},
		{"sandbox_process_logs", `{"process_id":"x","wait_seconds":601}`, false},
		{"sandbox_process_kill", `{"process_id":"safe","force":false}`, true},
		{"sandbox_process_kill", `{"process_id":"../x"}`, false},
		{"sandbox_process_kill", `{"process_id":"` + strings.Repeat("a", 129) + `"}`, false},
		{"sandbox_process_kill", `{"process_id":"x","force":"false"}`, false},
		{"sandbox_read_file", `{"path":"notes.txt","offset":1,"limit":2000}`, true},
		{"sandbox_read_file", `{"path":"notes.txt","offset":0}`, false},
		{"sandbox_read_file", `{"path":"notes.txt","limit":2001}`, false},
		{"sandbox_read_file", `{"path":"notes.txt","limit":0}`, false},
		{"sandbox_write_file", `{"path":"notes.txt","content":""}`, true},
		{"sandbox_write_file", `{"path":"notes.txt"}`, false},
		{"sandbox_write_file", `{"path":"notes.txt","content":null}`, false},
		{"sandbox_edit_file", `{"path":"notes.txt","old_text":"old","new_text":""}`, true},
		{"sandbox_edit_file", `{"path":"notes.txt","old_text":"","new_text":"new"}`, false},
		{"sandbox_edit_file", `{"path":"notes.txt","old_text":"old"}`, false},
		{"sandbox_edit_file", `{"path":"notes.txt","old_text":"old","new_text":null}`, false},
		{"sandbox_list_files", `{}`, true},
		{"sandbox_list_files", `{"depth":3}`, true},
		{"sandbox_list_files", `{"depth":0}`, false},
		{"sandbox_list_files", `{"depth":4}`, false},
		{"sandbox_list_files", `{"path":null}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.tool+"/"+tt.input, func(t *testing.T) {
			// Given
			schema, ok := definition(tt.tool).InputSchema.(*jsonschema.Schema)
			require.True(t, ok)
			resolved, err := schema.Resolve(nil)
			require.NoError(t, err)
			var value any // JSON Schema validation boundary.
			require.NoError(t, json.Unmarshal([]byte(tt.input), &value))
			// When
			err = resolved.Validate(value)
			// Then
			require.Equal(t, tt.valid, err == nil, "%v", err)
		})
	}
}

func TestContractPathsRejectControlFormatAndOversizedValues(t *testing.T) {
	// Given: path-bearing inputs share one policy. The schema bounds the
	// length, and parsePath refuses control, format and line-break characters.
	for _, tool := range Definitions(false) {
		schema, schemaOK := tool.InputSchema.(*jsonschema.Schema)
		require.True(t, schemaOK)
		for _, field := range []string{"path", "cwd"} {
			property, ok := schema.Properties[field]
			if !ok {
				continue
			}
			resolved, err := property.Resolve(nil)
			require.NoError(t, err)
			for _, tt := range []struct {
				name, value string
				valid       bool
			}{
				{"absolute", "/work/a.txt", true},
				{"relative", "a.txt", true},
				{"windows", `C:\Users\user\a.txt`, true},
				{"spaces", "/work/has spaces", true},
				{"maximum", strings.Repeat("界", 4096), true},
				{"oversized", strings.Repeat("界", 4097), false},
				{"empty", "", false},
				{"newline", "/a\nb", false},
				{"control", "/a\x00b", false},
				{"format", "/a\u200db", false},
				{"line separator", "/a\u2028b", false},
				{"paragraph separator", "/a\u2029b", false},
			} {
				t.Run(tool.Name+"/"+field+"/"+tt.name, func(t *testing.T) {
					// When
					validationErr := resolved.Validate(tt.value)
					if validationErr == nil {
						_, validationErr = parsePath(tt.value, 4096)
					}
					// Then
					require.Equal(t, tt.valid, validationErr == nil, "%v", validationErr)
				})
			}
		}
	}
}

func TestContractPatternsAvoidUnicodeClasses(t *testing.T) {
	// Given: Go and Unicode-mode JavaScript accept \p{…} classes in a pattern,
	// but some JSON Schema validators reject the whole pattern as invalid.
	for _, tool := range Definitions(false) {
		schema, ok := tool.InputSchema.(*jsonschema.Schema)
		require.True(t, ok)
		for name, property := range schema.Properties {
			// When / Then
			require.NotRegexp(t, `\\[pP]\{`, property.Pattern, "%s.%s", tool.Name, name)
		}
	}
}

func TestContractStructuredSchemasValidateResults(t *testing.T) {
	tests := []struct{ tool, result, invalid string }{
		{
			"sandbox_process_list", `{"processes":[{"process_id":"p1","command":"echo","status":"exited","exit_code":1}]}`,
			`{"processes":[{"process_id":"p1","command":"echo","status":"bogus"}]}`,
		},
		{"sandbox_process_kill", `{"status":"signaled","exit_code":137}`, `{"status":"running","exit_code":"zero"}`},
		{"sandbox_write_file", `{"path":"/a","bytes_written":0,"atomic":true}`, `{"path":"/a","bytes_written":-1}`},
		{
			"sandbox_edit_file", `{"path":"/a","replacements":1,"excerpts":[{"start_line":1,"text":"new"}],"omitted_excerpts":0,"atomic":true}`,
			`{"path":"/a","replacements":1,"excerpts":[{"start_line":0,"text":"new"}]}`,
		},
		{
			"sandbox_list_files", `{"path":"/","entries":[{"path":"a","type":"file","size":1,"modified_at":"2026-12-01T00:00:00Z"}]}`,
			`{"path":"/","entries":[{"path":"a","type":"other","size":1,"modified_at":"2026-12-01T00:00:00Z"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.tool, func(t *testing.T) {
			// Given
			schema, ok := definition(tt.tool).OutputSchema.(*jsonschema.Schema)
			require.True(t, ok)
			resolved, err := schema.Resolve(nil)
			require.NoError(t, err)
			for _, valid := range []bool{true, false} {
				t.Run(map[bool]string{true: "valid", false: "invalid"}[valid], func(t *testing.T) {
					raw := tt.invalid
					if valid {
						raw = tt.result
					}
					var value any // JSON Schema validation boundary.
					require.NoError(t, json.Unmarshal([]byte(raw), &value))
					// When
					validationErr := resolved.Validate(value)
					// Then
					require.Equal(t, valid, validationErr == nil, "%v", validationErr)
				})
			}
		})
	}
}

func TestWholeNumberTakesExactlyTheIntegersInRange(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  int64
		ok    bool
	}{
		{"5", 5, true},
		{"5.0", 5, true},
		{"1e1", 10, true},
		{"1E+2", 100, true},
		{"2.0E2", 200, true},
		{"0.1e2", 10, true},
		{"10e-1", 1, true},
		{"1.5e1", 15, true},
		{"-0", 0, true},
		{"-3.0", -3, true},
		{"0e99999999999999999999", 0, true},
		{"9007199254740993", 9007199254740993, true},
		{"9007199254740993.0", 9007199254740993, true},
		{"9223372036854775807", 9223372036854775807, true},
		{"9.223372036854775807e18", 9223372036854775807, true},
		{"1e18", 1000000000000000000, true},
		{"5.5", 0, false},
		{"1.0000000000000001", 0, false},
		{"1.55e1", 0, false},
		{"1e-400", 0, false},
		{"1e19", 0, false},
		{"1e400", 0, false},
		{"1e99999999999999999999", 0, false},
		{"9223372036854775808", 0, false},
		{`"5"`, 0, false},
		{"true", 0, false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			// When
			var n wholeNumber
			err := json.Unmarshal([]byte(tc.input), &n)
			// Then: the value read exactly, a fraction however small refused.
			if !tc.ok {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, int64(n))
		})
	}
}

func TestArgumentsThatDoNotDecodeAreTheCallersError(t *testing.T) {
	// Given: arguments a handler's input struct cannot take.
	var input struct {
		WaitSeconds int `json:"wait_seconds"`
	}
	// When
	result := (&call{}).failure(decodeArgs(json.RawMessage(`{"wait_seconds":"5"}`), &input))
	// Then: reported as a bad request, never as a daemon response.
	require.Equal(t, "BAD_REQUEST", result.Code)
	text, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.NotContains(t, text.Text, "daemon")
}

func FuzzExactIntegerAgreesWithExactArithmetic(f *testing.F) {
	for _, seed := range []string{"5", "5.0", "-3.0", "0.1e2", "10e-1", "1.0000000000000001", "9.223372036854775807e18", "1e19", "-0e5"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		var number json.Number
		if len(text) > 64 || json.Unmarshal([]byte(text), &number) != nil || number.String() != text {
			return
		}
		exact, parsed := new(big.Rat).SetString(text)
		if !parsed {
			return
		}
		// When
		value, ok := exactInteger(text)
		// Then: an integer in range exactly when exact arithmetic says so.
		want := exact.IsInt() && exact.Num().IsInt64()
		require.Equal(t, want, ok, text)
		if ok {
			require.Equal(t, exact.Num().Int64(), value, text)
		}
	})
}
