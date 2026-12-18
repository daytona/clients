// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

type schemaComparison struct {
	output bool
}

// compareSchemas permits new optional properties, relaxed required lists,
// changed descriptions and dropped input patterns. Existing inputs retain their
// types, defaults and bounds.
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
		differences, err := comparison.compareKeyword(left, key, left[key], right[key], path+"."+key)
		if err != nil {
			return nil, err
		}
		changes = append(changes, differences...)
	}
	return changes, nil
}

// compareKeyword compares one keyword of a schema object; baseSchema is the
// whole base object, for keywords that depend on their siblings.
func (comparison schemaComparison) compareKeyword(
	baseSchema map[string]json.RawMessage, key string, a, b json.RawMessage, location string,
) ([]string, error) {
	switch key {
	case "description":
		return nil, nil
	case "properties":
		differences, err := comparison.compareProperties(a, b, location)
		if err != nil {
			return nil, err
		}
		narrowed, err := comparison.compareNewProperties(baseSchema, a, b, location)
		return append(differences, narrowed...), err
	case "$defs", "definitions":
		return comparison.compareProperties(a, b, location)
	case "patternProperties", "dependentSchemas":
		differences, err := comparison.compareProperties(a, b, location)
		if err != nil {
			return nil, err
		}
		additions, err := comparison.compareProperties(b, a, location)
		return append(differences, additions...), err
	case "required":
		return comparison.compareRequired(a, b, location)
	case "enum":
		return compareEnum(a, b, location)
	case "not", "if":
		// What these accept takes effect inverted (not) or as a condition
		// (if), so a relaxation inside is no relaxation outside: a change is
		// reported in either direction.
		return comparison.compareBothWays(a, b, location)
	case "items", "additionalProperties", "unevaluatedProperties", "additionalItems",
		"unevaluatedItems", "contains", "then", "else", "propertyNames", "contentSchema":
		return comparison.compareOptionalSchemas(a, b, location)
	case "oneOf":
		// A value must match exactly one alternative, so relaxing one can make
		// a value match two and be refused: a change is reported either way.
		forward, err := comparison.compareSchemaLists(a, b, location, true)
		if err != nil || len(forward) > 0 {
			return forward, err
		}
		reverse, err := comparison.compareSchemaLists(b, a, location, true)
		return neutral(reverse), err
	case "allOf", "anyOf", "prefixItems":
		return comparison.compareSchemaLists(a, b, location, key != "prefixItems")
	default:
		return comparison.compareValueConstraint(key, a, b, location), nil
	}
}

// compareValueConstraint compares a keyword without a rule of its own.
// Dropping an input's pattern only widens what the input accepts; patterns
// can't be compared otherwise, so any other change still counts.
func (comparison schemaComparison) compareValueConstraint(
	key string, base, current json.RawMessage, path string,
) []string {
	if key == "pattern" && !comparison.output && len(current) == 0 {
		return nil
	}
	return compareConstraint(base, current, path)
}

func (comparison schemaComparison) compareOptionalSchemas(
	base, current json.RawMessage, path string,
) ([]string, error) {
	if len(base) > 0 && len(current) > 0 {
		return comparison.compareSchemas(base, current, path)
	}
	return compareConstraint(base, current, path), nil
}

// compareBothWays reports a change that compareOptionalSchemas would report
// from base to current or from current to base.
func (comparison schemaComparison) compareBothWays(base, current json.RawMessage, path string) ([]string, error) {
	forward, err := comparison.compareOptionalSchemas(base, current, path)
	if err != nil || len(forward) > 0 {
		return forward, err
	}
	reverse, err := comparison.compareOptionalSchemas(current, base, path)
	return neutral(reverse), err
}

// neutral rewords the findings of a comparison run from current to base: their
// messages describe the change backwards, so only their places are kept.
func neutral(differences []string) []string {
	for i, difference := range differences {
		if cut := strings.LastIndex(difference, ": "); cut >= 0 {
			differences[i] = difference[:cut] + ": constraint changed"
		}
	}
	return differences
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

// compareNewProperties checks each input property that current declares and
// base did not against the schema base gave that name: the patternProperties
// that match it, or else additionalProperties, where an absent or true value
// accepts anything. A value base accepted under it must stay accepted. When
// base refused the name (additionalProperties or a matching pattern false), a
// new optional property only widens the input.
func (comparison schemaComparison) compareNewProperties(
	baseSchema map[string]json.RawMessage, base, current json.RawMessage, path string,
) ([]string, error) {
	if comparison.output {
		return nil, nil
	}
	left, right, patterns := map[string]json.RawMessage{}, map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for _, item := range []struct {
		raw json.RawMessage
		dst *map[string]json.RawMessage
	}{{base, &left}, {current, &right}, {baseSchema["patternProperties"], &patterns}} {
		if len(item.raw) > 0 {
			if err := json.Unmarshal(item.raw, item.dst); err != nil {
				return nil, fmt.Errorf("%w: %s: %w", errInvalidContract, path, err)
			}
		}
	}
	additional := bytes.TrimSpace(baseSchema["additionalProperties"])
	if len(additional) == 0 || string(additional) == "true" {
		additional = []byte("{}")
	}
	var changes []string
	for _, key := range unionKeys(right, nil) {
		if _, existed := left[key]; existed {
			continue
		}
		governing, err := governingSchemas(patterns, additional, key)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", errInvalidContract, path, err)
		}
		for _, schema := range governing {
			differences, compareErr := comparison.compareSchemas(schema, right[key], path+"."+key)
			if compareErr != nil {
				return nil, compareErr
			}
			changes = append(changes, differences...)
		}
	}
	return changes, nil
}

// governingSchemas returns the schemas a base object gave a property name it
// did not declare: the patternProperties that match it, or else the
// additionalProperties schema. None when base refused the name.
func governingSchemas(patterns map[string]json.RawMessage, additional []byte, key string) ([]json.RawMessage, error) {
	var governing []json.RawMessage
	for _, pattern := range unionKeys(patterns, nil) {
		matcher, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("pattern %q: %w", pattern, err)
		}
		if !matcher.MatchString(key) {
			continue
		}
		if string(bytes.TrimSpace(patterns[pattern])) == "false" {
			// Every matching pattern applies: one that refuses the name
			// refuses it whatever the others accept.
			return nil, nil
		}
		governing = append(governing, patterns[pattern])
	}
	if len(governing) == 0 && bytes.HasPrefix(additional, []byte("{")) {
		governing = append(governing, json.RawMessage(additional))
	}
	return governing, nil
}

// compareEnum compares enum members as a set: their order carries no meaning.
func compareEnum(base, current json.RawMessage, path string) ([]string, error) {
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
	if len(left) != len(right) || len(base) == 0 != (len(current) == 0) {
		return []string{path + ": constraint changed"}, nil
	}
	used := make([]bool, len(right))
	for _, member := range left {
		found := false
		for j, candidate := range right {
			if !used[j] && equalJSON(member, candidate) {
				used[j], found = true, true
				break
			}
		}
		if !found {
			return []string{path + ": constraint changed"}, nil
		}
	}
	return nil, nil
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
