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

// compareSchemas permits new optional properties, relaxed required lists, and
// changed descriptions. Existing inputs retain their types, defaults and bounds.
func compareSchemas(base, current json.RawMessage, path string) ([]string, error) {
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
			differences, err = compareProperties(a, b, location)
		case "patternProperties", "dependentSchemas":
			differences, err = compareProperties(a, b, location)
			if err == nil {
				var additions []string
				additions, err = compareProperties(b, a, location)
				differences = append(differences, additions...)
			}
		case "required":
			differences, err = compareRequired(a, b, location)
		case "items", "additionalProperties", "unevaluatedProperties", "additionalItems",
			"unevaluatedItems", "contains", "not", "if", "then", "else", "propertyNames", "contentSchema":
			differences, err = compareOptionalSchemas(a, b, location)
		case "allOf", "anyOf", "oneOf", "prefixItems":
			differences, err = compareSchemaLists(a, b, location)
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

func compareOptionalSchemas(base, current json.RawMessage, path string) ([]string, error) {
	if len(base) > 0 && len(current) > 0 {
		return compareSchemas(base, current, path)
	}
	return compareConstraint(base, current, path), nil
}

func compareConstraint(base, current json.RawMessage, path string) []string {
	if equalJSON(base, current) {
		return nil
	}
	return []string{path + ": constraint changed"}
}

func compareProperties(base, current json.RawMessage, path string) ([]string, error) {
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
			changes = append(changes, path+"."+key+": input removed or renamed")
			continue
		}
		differences, err := compareSchemas(left[key], next, path+"."+key)
		if err != nil {
			return nil, err
		}
		changes = append(changes, differences...)
	}
	return changes, nil
}

func compareRequired(base, current json.RawMessage, path string) ([]string, error) {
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
	for _, name := range right {
		if !slices.Contains(left, name) {
			changes = append(changes, path+"."+name+": input became required")
		}
	}
	return changes, nil
}

func compareSchemaLists(base, current json.RawMessage, path string) ([]string, error) {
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
		differences, err := compareSchemas(left[i], right[i], fmt.Sprintf("%s[%d]", path, i))
		if err != nil {
			return nil, err
		}
		changes = append(changes, differences...)
	}
	return changes, nil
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
