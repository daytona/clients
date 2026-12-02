// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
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

func redacts(schema *apiindex.Schema) bool {
	return schema.Redact || schema.WriteOnly || strings.EqualFold(schema.Format, "password")
}

// filterResponseNode keeps the fields that the declaring schemas declare and
// redacts every value that a schema the node may belong to redacts. Both sets
// start as the response schema. At a oneOf or anyOf, the declaring set takes
// the alternatives that a listed open-enum value identifies, and the possible
// set every alternative the node fits with its open enums read as open: a
// value added to an open enum after the index was generated can narrow what is
// kept, never what is redacted.
func filterResponseNode(n *responseNode, declaring, possible schemaSet) int {
	active := declaring.expand(n, true)
	possible = possible.expand(n, false)
	for _, set := range []schemaSet{active, possible} {
		for _, schema := range set {
			if redacts(schema) {
				*n = responseNode{kind: '"', scalar: []byte(`"[redacted]"`)}
				return 0
			}
		}
	}
	omitted := 0
	switch n.kind {
	case '{':
		for name, child := range n.object {
			children, open := active.property(name)
			if len(children) == 0 {
				delete(n.object, name)
				omitted++
				continue
			}
			possibleChildren, possiblyOpen := possible.property(name)
			if (open || possiblyOpen) && credentialName(name) {
				*child = responseNode{kind: '"', scalar: []byte(`"[redacted]"`)}
				continue
			}
			omitted += filterResponseNode(child, children, possibleChildren)
		}
	case '[':
		items, possibleItems := active.items(), possible.items()
		for _, child := range n.array {
			omitted += filterResponseNode(child, items, possibleItems)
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

func (schemas schemaSet) items() schemaSet {
	var items schemaSet
	for _, schema := range schemas {
		if schema.Items != nil {
			items = append(items, schema.Items)
		} else if schema.Open || schema.Type == "array" {
			items = append(items, &apiindex.Schema{Open: true})
		}
	}
	return items
}

// expand selects the type- and enum-compatible alternatives, narrowed by
// listed open-enum values or not (see matchingAlternatives), but retains every
// applicable redaction. Ambiguous alternatives combine declarations.
func (schemas schemaSet) expand(n *responseNode, narrowed bool) schemaSet {
	var result schemaSet
	seen := make(map[*apiindex.Schema]bool)
	var visit func(*apiindex.Schema)
	visit = func(schema *apiindex.Schema) {
		if schema == nil || seen[schema] {
			return
		}
		seen[schema] = true
		if redacts(schema) {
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
			for _, child := range matchingAlternatives(n, alternatives, narrowed) {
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
// lists the values known when the index was generated. Read as open, it admits
// any value: every alternative the node could belong to matches. Narrowed, a
// value that one of the alternatives lists at a property identifies its
// alternatives there, as a closed enum would, while a value none of them lists
// there rules out no alternative; when that leaves none, the open reading
// applies. Redaction uses the open reading (filterResponseNode).
func matchingAlternatives(n *responseNode, alternatives []*apiindex.Schema, narrowed bool) []*apiindex.Schema {
	var known map[string][]json.RawMessage
	if narrowed {
		walk := listing{known: make(map[string][]json.RawMessage), seen: make(map[listedAt]bool), branch: make(map[*apiindex.Schema]bool)}
		for _, child := range alternatives {
			walk.add(child, "", 0)
		}
		known = walk.known
	}
	var matched []*apiindex.Schema
	for _, child := range alternatives {
		if matchesResponseSchema(n, child, make(map[*apiindex.Schema]bool), known, "") {
			matched = append(matched, child)
		}
	}
	if narrowed && len(matched) == 0 {
		return matchingAlternatives(n, alternatives, false)
	}
	return matched
}

// listedAt is a schema at a property path: one schema can describe several
// properties, and its values count at each.
type listedAt struct {
	schema *apiindex.Schema
	path   string
}

// listing records the values the open enums in alternatives list, by the
// property path they describe ("" for the node itself), following the parts
// matchesResponseSchema reads.
type listing struct {
	known map[string][]json.RawMessage
	seen  map[listedAt]bool
	// branch holds the schemas on the walk's current branch: one that contains
	// itself ends the walk instead of growing the path, and the values it lists
	// deeper count as unlisted there, which only combines alternatives.
	branch map[*apiindex.Schema]bool
}

// maxListingDepth is the deepest property path a response can reach
// (checkJSONDepth); a deeper path names nothing.
const maxListingDepth = 1000

func (l *listing) add(schema *apiindex.Schema, path string, depth int) {
	if schema == nil || depth > maxListingDepth || l.seen[listedAt{schema, path}] || l.branch[schema] {
		return
	}
	l.seen[listedAt{schema, path}] = true
	l.branch[schema] = true
	defer delete(l.branch, schema)
	if schema.OpenEnum {
		l.known[path] = append(l.known[path], schema.Enum...)
	}
	for name, child := range schema.Properties {
		if child != nil && len(child.Enum) > 0 {
			l.add(child, propertyPath(path, name), depth+1)
		}
	}
	for _, parts := range [][]*apiindex.Schema{schema.AllOf, schema.AnyOf, schema.OneOf} {
		for _, part := range parts {
			l.add(part, path, depth)
		}
	}
}

// propertyPath appends a property name, quoted, so that a name holding a
// separator cannot read as two names.
func propertyPath(path, name string) string {
	return path + strconv.Quote(name)
}

// enumAdmits reports whether an enum admits a node's value. A closed enum
// admits only the values it lists; an open one also admits a value that is not
// among known, the values the alternatives list at its path (any value when
// known is nil).
func enumAdmits(n *responseNode, schema *apiindex.Schema, known []json.RawMessage) bool {
	for _, value := range schema.Enum {
		if matchesResponseEnum(n, value) {
			return true
		}
	}
	if !schema.OpenEnum {
		return false
	}
	for _, value := range known {
		if matchesResponseEnum(n, value) {
			return false
		}
	}
	return true
}

// matchesResponseSchema reports whether a node at a property path fits a
// schema; known holds the values the alternatives' open enums list, by path,
// or is nil to read every open enum as open.
func matchesResponseSchema(
	n *responseNode, schema *apiindex.Schema, seen map[*apiindex.Schema]bool, known map[string][]json.RawMessage, path string,
) bool {
	if !schemaTypeMatches(n, schema) {
		return false
	}
	if seen[schema] {
		return true
	}
	seen[schema] = true
	defer delete(seen, schema)
	if len(schema.Enum) > 0 && !enumAdmits(n, schema, known[path]) {
		return false
	}
	for name, child := range schema.Properties {
		// Enum properties distinguish object alternatives without depending on
		// undeclared fields or guessing a discriminator property name.
		if actual := n.object[name]; actual != nil && len(child.Enum) > 0 &&
			!matchesResponseSchema(actual, child, seen, known, propertyPath(path, name)) {
			return false
		}
	}
	for _, child := range schema.AllOf {
		if !matchesResponseSchema(n, child, seen, known, path) {
			return false
		}
	}
	for _, alternatives := range [][]*apiindex.Schema{schema.AnyOf, schema.OneOf} {
		if len(alternatives) == 0 {
			continue
		}
		matched := false
		for _, child := range alternatives {
			matched = matched || matchesResponseSchema(n, child, seen, known, path)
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
