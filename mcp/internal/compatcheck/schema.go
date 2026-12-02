// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
)

type schemaComparison struct {
	output bool
}

// compareSchemas permits new optional properties, relaxed required lists, and
// changed descriptions. Existing inputs retain their types, defaults and bounds.
func compareSchemas(base, current json.RawMessage, path string) ([]string, error) {
	return (schemaComparison{}).compareSchemas(base, current, path)
}

// Output comparisons allow new fields but preserve existing required guarantees.
func (comparison schemaComparison) compareSchemas(base, current json.RawMessage, path string) ([]string, error) {
	var left, right map[string]json.RawMessage
	if !bytes.HasPrefix(bytes.TrimSpace(base), []byte("{")) ||
		!bytes.HasPrefix(bytes.TrimSpace(current), []byte("{")) {
		if equalJSON(base, current) {
			return nil, nil
		}
		return []string{path + ": schema changed"}, nil
	}
	if err := json.Unmarshal(base, &left); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errInvalidContract, path, err)
	}
	if err := json.Unmarshal(current, &right); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errInvalidContract, path, err)
	}
	var changes []string
	for _, key := range unionKeys(left, right) {
		a, b := left[key], right[key]
		location := path + "." + key
		var differences []string
		var err error
		switch key {
		case "description":
			continue
		case "properties", "$defs", "definitions":
			differences, err = comparison.compareProperties(a, b, location)
		case "patternProperties", "dependentSchemas":
			differences, err = comparison.compareProperties(a, b, location)
			if err == nil {
				var additions []string
				additions, err = comparison.compareProperties(b, a, location)
				differences = append(differences, additions...)
			}
		case "required":
			differences, err = comparison.compareRequired(a, b, location)
		case "items", "additionalProperties", "unevaluatedProperties", "additionalItems",
			"unevaluatedItems", "contains", "not", "if", "then", "else", "propertyNames", "contentSchema":
			differences, err = comparison.compareOptionalSchemas(a, b, location)
		case "allOf", "anyOf", "oneOf", "prefixItems":
			differences, err = comparison.compareSchemaLists(a, b, location, key != "prefixItems")
		default:
			differences = compareConstraint(a, b, location)
		}
		if err != nil {
			return nil, err
		}
		changes = append(changes, differences...)
	}
	return changes, nil
}

func (comparison schemaComparison) compareOptionalSchemas(
	base, current json.RawMessage, path string,
) ([]string, error) {
	if len(base) > 0 && len(current) > 0 {
		return comparison.compareSchemas(base, current, path)
	}
	return compareConstraint(base, current, path), nil
}

func compareConstraint(base, current json.RawMessage, path string) []string {
	if equalJSON(base, current) {
		return nil
	}
	return []string{path + ": constraint changed"}
}

func (comparison schemaComparison) compareProperties(base, current json.RawMessage, path string) ([]string, error) {
	left, right := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for _, item := range []struct {
		raw json.RawMessage
		dst *map[string]json.RawMessage
	}{{base, &left}, {current, &right}} {
		if len(item.raw) > 0 {
			if err := json.Unmarshal(item.raw, item.dst); err != nil {
				return nil, fmt.Errorf("%w: %s: %w", errInvalidContract, path, err)
			}
		}
	}
	var changes []string
	for _, key := range unionKeys(left, nil) {
		next, ok := right[key]
		if !ok {
			kind := "input"
			if comparison.output {
				kind = "output"
			}
			changes = append(changes, path+"."+key+": "+kind+" removed or renamed")
			continue
		}
		differences, err := comparison.compareSchemas(left[key], next, path+"."+key)
		if err != nil {
			return nil, err
		}
		changes = append(changes, differences...)
	}
	return changes, nil
}

func (comparison schemaComparison) compareRequired(base, current json.RawMessage, path string) ([]string, error) {
	var left, right []string
	for _, item := range []struct {
		raw json.RawMessage
		dst *[]string
	}{{base, &left}, {current, &right}} {
		if len(item.raw) > 0 {
			if err := json.Unmarshal(item.raw, item.dst); err != nil {
				return nil, fmt.Errorf("%w: %s: %w", errInvalidContract, path, err)
			}
		}
	}
	var changes []string
	message := ": input became required"
	if comparison.output {
		left, right = right, left
		message = ": output became optional"
	}
	for _, name := range right {
		if !slices.Contains(left, name) {
			changes = append(changes, path+"."+name+message)
		}
	}
	return changes, nil
}

// compareSchemaLists compares alternatives in order. When their order carries
// no meaning (allOf, anyOf, oneOf), alternatives that only moved are not a
// change.
func (comparison schemaComparison) compareSchemaLists(
	base, current json.RawMessage, path string, unordered bool,
) ([]string, error) {
	var left, right []json.RawMessage
	for _, item := range []struct {
		raw json.RawMessage
		dst *[]json.RawMessage
	}{{base, &left}, {current, &right}} {
		if len(item.raw) > 0 {
			if err := json.Unmarshal(item.raw, item.dst); err != nil {
				return nil, fmt.Errorf("%w: %s: %w", errInvalidContract, path, err)
			}
		}
	}
	if len(left) != len(right) {
		return []string{path + ": schema alternatives changed"}, nil
	}
	var changes []string
	for i := range left {
		differences, err := comparison.compareSchemas(left[i], right[i], fmt.Sprintf("%s[%d]", path, i))
		if err != nil {
			return nil, err
		}
		changes = append(changes, differences...)
	}
	if len(changes) == 0 || !unordered {
		return changes, nil
	}
	moved, err := comparison.reordered(left, right, path)
	if err != nil || moved {
		return nil, err
	}
	return changes, nil
}

// reordered reports whether each base alternative is unchanged in a distinct
// current alternative. The greedy pairing can only miss a reordering, which
// reports a change, never hide one.
func (comparison schemaComparison) reordered(left, right []json.RawMessage, path string) (bool, error) {
	used := make([]bool, len(right))
	for _, base := range left {
		found := false
		for j, current := range right {
			if used[j] {
				continue
			}
			differences, err := comparison.compareSchemas(base, current, path)
			if err != nil {
				return false, err
			}
			if len(differences) == 0 {
				used[j], found = true, true
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	return true, nil
}

func equalJSON(left, right json.RawMessage) bool {
	if len(left) == 0 || len(right) == 0 {
		return len(left) == len(right)
	}
	// This boundary compares arbitrary JSON keyword values, including future
	// annotations. They never escape as untyped values into the checker.
	var a, b any
	leftDecoder := json.NewDecoder(bytes.NewReader(left))
	leftDecoder.UseNumber()
	if err := leftDecoder.Decode(&a); err != nil {
		return false
	}
	rightDecoder := json.NewDecoder(bytes.NewReader(right))
	rightDecoder.UseNumber()
	if err := rightDecoder.Decode(&b); err != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}
