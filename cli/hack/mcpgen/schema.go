// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

type schemaWalker struct {
	components components
	review     classification
	unreviewed map[string]bool
	response   bool
	active     map[*wireSchema]bool
}

type schemaPosition struct {
	name       string
	depth      int
	references int
}

func (w *schemaWalker) walk(raw *wireSchema, pos schemaPosition) *Schema {
	if raw == nil {
		return nil
	}
	if w.active[raw] || pos.depth > 128 || pos.references > 128 {
		// A recursive or excessive subtree is opaque, never permissive.
		return &Schema{Redact: w.response}
	}
	w.active[raw] = true
	defer delete(w.active, raw)
	if raw.Ref != "" {
		name, ok := strings.CutPrefix(raw.Ref, "#/components/schemas/")
		target, found := w.components.Schemas[unescapePointer(name)]
		if !ok || !found || target == nil {
			w.unreviewed["schema "+pos.name+": unresolved "+raw.Ref] = true
			return &Schema{Redact: w.response}
		}
		resolved := w.walk(target, schemaPosition{name: unescapePointer(name), depth: pos.depth, references: pos.references + 1})
		if raw.Description != "" {
			resolved.Description = short(raw.Description)
			if w.response {
				resolved.Description = raw.Description
			}
		}
		// Reference siblings may strengthen redaction but can never weaken it.
		resolved.Redact = resolved.Redact || raw.WriteOnly || raw.Format == "password"
		resolved.WriteOnly = resolved.WriteOnly || raw.WriteOnly
		resolved.Nullable = resolved.Nullable || raw.Nullable
		resolved.ReadOnly = resolved.ReadOnly || raw.ReadOnly
		resolved.OpenEnum = resolved.OpenEnum || raw.OpenEnum
		if len(raw.Default) > 0 {
			resolved.Default = raw.Default
		}
		siblings := constraints(raw)
		siblings.Enum = raw.Enum
		// Reference siblings are conjunctive, not overrides of target bounds.
		if hasBounds(siblings) || len(siblings.Enum) > 0 {
			resolved.AllOf = append(resolved.AllOf, siblings)
		}
		return resolved
	}
	out := constraints(raw)
	out.Format, out.Description, out.Required = raw.Format, short(raw.Description), raw.Required
	out.Enum, out.Nullable = raw.Enum, raw.Nullable
	out.Redact, out.WriteOnly = raw.WriteOnly || raw.Format == "password", raw.WriteOnly
	if w.response {
		out.Description = raw.Description
	}
	var typeAlternatives []*Schema
	out.Type, out.Nullable, typeAlternatives = schemaType(raw.Type, out.Nullable)
	if len(typeAlternatives) > 0 {
		out.AllOf = append(out.AllOf, &Schema{AnyOf: typeAlternatives})
	}
	if !w.response && pos.depth >= 4 {
		// Deeper request fields are not listed. The object stays open, so the
		// fields it takes are not presented as refused.
		out.Open = out.Type == "object" || len(raw.Properties) > 0
		return out
	}
	if len(raw.Properties) > 0 {
		out.Properties = make(map[string]*Schema, len(raw.Properties))
	}
	for _, key := range slices.Sorted(maps.Keys(raw.Properties)) {
		childPos := schemaPosition{name: pos.name + "." + key, depth: pos.depth + 1}
		child := w.walk(raw.Properties[key], childPos)
		if child == nil {
			child = &Schema{Redact: w.response}
		}
		if w.response && (sensitive(key) || w.marked(raw.Properties[key])) {
			switch w.review.Properties[childPos.name] {
			case "keep":
				// Password and write-only markers always win.
			case "redact":
				child.Redact = true
			default:
				child.Redact = true
				w.unreviewed["property "+childPos.name] = true
			}
		}
		out.Properties[key] = child
	}
	next := schemaPosition{name: pos.name, depth: pos.depth + 1}
	out.Items = w.walk(raw.Items, next)
	// Alternatives describe this same value, so they do not nest it deeper.
	same := schemaPosition{name: pos.name, depth: pos.depth, references: pos.references}
	for _, branch := range raw.AnyOf {
		out.AnyOf = append(out.AnyOf, w.walk(branch, same))
	}
	for _, branch := range raw.OneOf {
		out.OneOf = append(out.OneOf, w.walk(branch, same))
	}
	for _, branch := range raw.AllOf {
		out.AllOf = append(out.AllOf, w.walk(branch, same))
	}
	switch string(raw.AdditionalProperties) {
	case "true":
		out.Open = true
	case "", "false", "null":
		out.Open = (out.Type == "object" && len(raw.Properties) == 0 &&
			len(raw.AllOf)+len(raw.AnyOf)+len(raw.OneOf) == 0 &&
			string(raw.AdditionalProperties) != "false")
	default:
		var additional wireSchema
		if err := json.Unmarshal(raw.AdditionalProperties, &additional); err != nil {
			w.unreviewed["schema "+pos.name+": unsupported additionalProperties"] = true
		} else {
			out.Open = true
			out.AdditionalProperties = w.walk(&additional, next)
		}
	}
	return out
}

func (w *schemaWalker) marked(raw *wireSchema) bool {
	for range 128 {
		if raw == nil {
			return false
		}
		if raw.WriteOnly || raw.Format == "password" {
			return true
		}
		name, ok := strings.CutPrefix(raw.Ref, "#/components/schemas/")
		if !ok {
			return false
		}
		raw = w.components.Schemas[unescapePointer(name)]
	}
	return false
}

func schemaType(raw json.RawMessage, nullable bool) (string, bool, []*Schema) {
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return single, nullable, nil
	}
	var types []string
	var alternatives []*Schema
	if json.Unmarshal(raw, &types) == nil {
		for _, kind := range types {
			if kind == "null" {
				nullable = true
			} else {
				single = kind
				alternatives = append(alternatives, &Schema{Type: kind})
			}
		}
	}
	if len(alternatives) > 1 {
		if nullable {
			alternatives = append(alternatives, &Schema{Type: "null"})
		}
		return "", nullable, alternatives
	}
	if single == "" && nullable && len(types) > 0 {
		return "null", nullable, nil // Only null, not any value.
	}
	return single, nullable, nil
}

func sensitive(name string) bool {
	name = strings.ToLower(name)
	for _, part := range []string{"token", "signature", "password", "secret", "credential", "key", "url"} {
		if strings.Contains(name, part) {
			return true
		}
	}
	return false
}

func short(text string) string {
	runes := []rune(text)
	if len(runes) > 160 {
		return string(runes[:160])
	}
	return text
}

func unescapePointer(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "~1", "/"), "~0", "~")
}
