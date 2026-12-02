// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"strconv"
	"strings"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
)

type schemaSet []*apiindex.Schema

func credentialName(name string) bool {
	name = strings.ToLower(name)
	for _, marker := range []string{"token", "signature", "password", "secret", "credential", "key", "url"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

func filterResponseNode(n *responseNode, schemas schemaSet) int {
	active := schemas.expand(n)
	for _, schema := range active {
		if schema.Redact || schema.WriteOnly || strings.EqualFold(schema.Format, "password") {
			*n = responseNode{kind: '"', scalar: []byte(`"[redacted]"`)}
			return 0
		}
	}
	omitted := 0
	switch n.kind {
	case '{':
		for name, child := range n.object {
			children, open := active.property(name)
			if open && credentialName(name) {
				*child = responseNode{kind: '"', scalar: []byte(`"[redacted]"`)}
				continue
			}
			if len(children) == 0 {
				delete(n.object, name)
				omitted++
				continue
			}
			omitted += filterResponseNode(child, children)
		}
	case '[':
		var items schemaSet
		for _, schema := range active {
			if schema.Items != nil {
				items = append(items, schema.Items)
			} else if schema.Open || schema.Type == "array" {
				items = append(items, &apiindex.Schema{Open: true})
			}
		}
		for _, child := range n.array {
			omitted += filterResponseNode(child, items)
		}
	default:
		allowed := false
		for _, schema := range active {
			if schemaTypeMatches(n, schema) {
				allowed = true
			}
		}
		if !allowed {
			*n = responseNode{kind: 'n', scalar: []byte("null")}
		}
	}
	return omitted
}

func (schemas schemaSet) property(name string) (schemaSet, bool) {
	var children schemaSet
	open := false
	for _, schema := range schemas {
		if child := schema.Properties[name]; child != nil {
			children = append(children, child)
			continue
		}
		if schema.Open || schema.AdditionalProperties != nil {
			open = true
			child := schema.AdditionalProperties
			if child == nil {
				child = &apiindex.Schema{Open: true}
			}
			children = append(children, child)
		}
	}
	return children, open
}

// expand selects type/enum-compatible alternatives, but retains every applicable
// redaction. Ambiguous alternatives combine declarations; redaction always wins.
func (schemas schemaSet) expand(n *responseNode) schemaSet {
	var result schemaSet
	seen := make(map[*apiindex.Schema]bool)
	var visit func(*apiindex.Schema)
	visit = func(schema *apiindex.Schema) {
		if schema == nil || seen[schema] {
			return
		}
		seen[schema] = true
		if schema.Redact || schema.WriteOnly || strings.EqualFold(schema.Format, "password") {
			result = append(result, schema)
			return
		}
		if !schemaTypeMatches(n, schema) {
			return
		}
		if schema.Type != "" || schema.Open || len(schema.Properties) > 0 || schema.Items != nil || schema.AdditionalProperties != nil || len(schema.Enum) > 0 || schema.Nullable {
			result = append(result, schema)
		}
		for _, child := range schema.AllOf {
			visit(child)
		}
		for _, alternatives := range [][]*apiindex.Schema{schema.AnyOf, schema.OneOf} {
			for _, child := range matchingAlternatives(n, alternatives) {
				visit(child)
			}
		}
	}
	for _, schema := range schemas {
		visit(schema)
	}
	return result
}

// matchingAlternatives returns the alternatives a node matches. An open enum
// lists the values known when the index was generated: a value an alternative
// lists picks the alternatives as a closed enum would, and only when no
// alternative matches that way (a value added later) do open enums accept it,
// so the alternatives it fits combine and redaction still wins.
func matchingAlternatives(n *responseNode, alternatives []*apiindex.Schema) []*apiindex.Schema {
	for _, openEnums := range []bool{false, true} {
		var matched []*apiindex.Schema
		for _, child := range alternatives {
			if matchesResponseSchema(n, child, make(map[*apiindex.Schema]bool), openEnums) {
				matched = append(matched, child)
			}
		}
		if len(matched) > 0 {
			return matched
		}
	}
	return nil
}

// matchesResponseSchema reports whether a node fits a schema; with openEnums,
// an open enum accepts a value it does not list.
func matchesResponseSchema(n *responseNode, schema *apiindex.Schema, seen map[*apiindex.Schema]bool, openEnums bool) bool {
	if !schemaTypeMatches(n, schema) {
		return false
	}
	if seen[schema] {
		return true
	}
	seen[schema] = true
	defer delete(seen, schema)
	if len(schema.Enum) > 0 && !(openEnums && schema.OpenEnum) {
		match := false
		for _, value := range schema.Enum {
			if matchesResponseEnum(n, value) {
				match = true
			}
		}
		if !match {
			return false
		}
	}
	for name, child := range schema.Properties {
		// Enum properties distinguish object alternatives without depending on
		// undeclared fields or guessing a discriminator property name.
		if actual := n.object[name]; actual != nil && len(child.Enum) > 0 && !(openEnums && child.OpenEnum) &&
			!matchesResponseSchema(actual, child, seen, openEnums) {
			return false
		}
	}
	for _, child := range schema.AllOf {
		if !matchesResponseSchema(n, child, seen, openEnums) {
			return false
		}
	}
	for _, alternatives := range [][]*apiindex.Schema{schema.AnyOf, schema.OneOf} {
		if len(alternatives) == 0 {
			continue
		}
		matched := false
		for _, child := range alternatives {
			matched = matched || matchesResponseSchema(n, child, seen, openEnums)
		}
		if !matched {
			return false
		}
	}
	return true
}

func schemaTypeMatches(n *responseNode, schema *apiindex.Schema) bool {
	if schema == nil || n == nil {
		return false
	}
	if n.kind == 'n' && schema.Nullable {
		return true
	}
	switch schema.Type {
	case "object":
		return n.kind == '{'
	case "array":
		return n.kind == '['
	case "string":
		return n.kind == '"'
	case "integer":
		return n.kind == '0' && integralNumber(string(n.scalar))
	case "number":
		return n.kind == '0'
	case "boolean":
		return n.kind == 'b'
	case "null":
		return n.kind == 'n'
	case "":
		switch {
		case len(schema.Properties) > 0 || schema.AdditionalProperties != nil:
			return n.kind == '{'
		case schema.Items != nil:
			return n.kind == '['
		default:
			return true
		}
	default:
		return false
	}
}

// integralNumber reports whether a JSON number has no nonzero digit below the
// units place, as JSON Schema's integer requires (1.0 and 1e2 are integers).
// It reads the text, so an extreme exponent costs nothing; one that does not
// fit an int64 is not an integer here.
func integralNumber(raw string) bool {
	mantissa, exponent := raw, int64(0)
	if i := strings.IndexAny(raw, "eE"); i >= 0 {
		e, err := strconv.ParseInt(raw[i+1:], 10, 64)
		if err != nil {
			return false
		}
		mantissa, exponent = raw[:i], e
	}
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(mantissa, "-"), ".")
	significant := strings.TrimRight(whole+fraction, "0")
	return significant == "" || int64(len(significant)) <= int64(len(whole))+exponent
}
