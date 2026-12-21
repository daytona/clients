// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
)

const maxContractBytes = 4 << 20

var errInvalidContract = errors.New("invalid tool contract")

type contract struct {
	Tools         []toolContract    `json:"tools"`
	ErrorCodes    []codeDescription `json:"error_codes"`
	JSONRPCErrors []rpcDescription  `json:"jsonrpc_errors"`
}

type toolContract struct {
	Name         string          `json:"name"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
	Annotations  json.RawMessage `json:"annotations"`
}

type codeDescription struct {
	Code        string `json:"code"`
	Description string `json:"description"`
}

type rpcDescription struct {
	Code        int    `json:"code"`
	Description string `json:"description"`
}

func readContract(reader io.Reader) (contract, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxContractBytes+1))
	if err != nil {
		return contract{}, fmt.Errorf("read contract: %w", err)
	}
	if len(data) > maxContractBytes {
		return contract{}, fmt.Errorf("%w: exceeds %d bytes", errInvalidContract, maxContractBytes)
	}
	var result contract
	if decodeErr := json.Unmarshal(data, &result); decodeErr != nil {
		return contract{}, fmt.Errorf("%w: %w", errInvalidContract, decodeErr)
	}
	if validationErr := result.validate(); validationErr != nil {
		return contract{}, validationErr
	}
	return result, nil
}

func (result contract) validate() error {
	if result.Tools == nil || result.ErrorCodes == nil || result.JSONRPCErrors == nil {
		return fmt.Errorf("%w: tools, error_codes and jsonrpc_errors must be arrays", errInvalidContract)
	}
	seen := make(map[string]bool)
	for _, tool := range result.Tools {
		if tool.Name == "" || seen[tool.Name] {
			return fmt.Errorf("%w: empty or duplicate tool name %q", errInvalidContract, tool.Name)
		}
		seen[tool.Name] = true
		if err := tool.validateSchemas(); err != nil {
			return err
		}
	}
	codes := make(map[string]bool)
	for _, code := range result.ErrorCodes {
		if code.Code == "" || codes[code.Code] {
			return fmt.Errorf("%w: empty or duplicate error code %q", errInvalidContract, code.Code)
		}
		codes[code.Code] = true
	}
	rpcCodes := make(map[int]bool)
	for _, code := range result.JSONRPCErrors {
		if rpcCodes[code.Code] {
			return fmt.Errorf("%w: duplicate JSON-RPC error code %d", errInvalidContract, code.Code)
		}
		rpcCodes[code.Code] = true
	}
	return nil
}

func (tool toolContract) validateSchemas() error {
	for _, item := range []struct {
		name string
		raw  json.RawMessage
	}{{"input", tool.InputSchema}, {"output", tool.OutputSchema}} {
		if item.name == "output" && len(item.raw) == 0 {
			continue
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(item.raw, &schema); err != nil {
			return fmt.Errorf("%w: %s %s schema: %w", errInvalidContract, tool.Name, item.name, err)
		}
		if schema.Type != "object" {
			return fmt.Errorf("%w: %s %s must be an object schema", errInvalidContract, tool.Name, item.name)
		}
		if _, err := schema.Resolve(nil); err != nil {
			return fmt.Errorf("%w: %s %s schema: %w", errInvalidContract, tool.Name, item.name, err)
		}
	}
	return nil
}

func compareContracts(base, current contract) ([]string, error) {
	var changes []string
	tools := make(map[string]toolContract, len(current.Tools))
	for _, tool := range current.Tools {
		tools[tool.Name] = tool
	}
	for _, old := range base.Tools {
		next, ok := tools[old.Name]
		if !ok {
			changes = append(changes, old.Name+": tool removed or renamed")
			continue
		}
		changes = append(changes, compareAnnotations(old.Name, old.Annotations, next.Annotations)...)
		differences, err := compareSchemas(old.InputSchema, next.InputSchema, old.Name+".input")
		if err != nil {
			return nil, err
		}
		changes = append(changes, differences...)
		if len(old.OutputSchema) > 0 {
			output := schemaComparison{output: true}
			differences, err = output.compareSchemas(old.OutputSchema, next.OutputSchema, old.Name+".output")
			if err != nil {
				return nil, err
			}
			changes = append(changes, differences...)
		}
	}
	codes := make(map[string]bool)
	for _, code := range current.ErrorCodes {
		codes[code.Code] = true
	}
	for _, code := range base.ErrorCodes {
		if !codes[code.Code] {
			changes = append(changes, "error code removed or renamed: "+code.Code)
		}
	}
	rpcCodes := make(map[int]bool)
	for _, code := range current.JSONRPCErrors {
		rpcCodes[code.Code] = true
	}
	for _, code := range base.JSONRPCErrors {
		if !rpcCodes[code.Code] {
			changes = append(changes, fmt.Sprintf("JSON-RPC error code removed or changed: %d", code.Code))
		}
	}
	slices.Sort(changes)
	return changes, nil
}

// compareAnnotations reports a tool's changed annotations. VERSIONING.md allows
// one change within 2.x: destructiveHint or openWorldHint turning from false to
// true, which only makes clients more careful.
func compareAnnotations(name string, old, next json.RawMessage) []string {
	if equalJSON(old, next) {
		return nil
	}
	changed := []string{name + ": annotations changed"}
	// Only two objects have hints to compare: null turning into {} changed.
	var before, after map[string]json.RawMessage
	if json.Unmarshal(old, &before) != nil || json.Unmarshal(next, &after) != nil || before == nil || after == nil {
		return changed
	}
	for _, key := range unionKeys(before, after) {
		if equalJSON(before[key], after[key]) {
			continue
		}
		if (key == "destructiveHint" || key == "openWorldHint") && turnedTrue(before[key], after[key]) {
			continue
		}
		return changed
	}
	return nil
}

// turnedTrue reports whether a hint went from an explicit false to true. An
// unset or null hint has no value to compare.
func turnedTrue(before, after json.RawMessage) bool {
	var was, is *bool
	if json.Unmarshal(before, &was) != nil || json.Unmarshal(after, &is) != nil {
		return false
	}
	return was != nil && is != nil && !*was && *is
}

func unionKeys(left, right map[string]json.RawMessage) []string {
	keys := slices.AppendSeq(slices.Collect(maps.Keys(left)), maps.Keys(right))
	slices.Sort(keys)
	return slices.Compact(keys)
}
