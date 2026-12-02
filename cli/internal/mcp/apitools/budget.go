// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"unicode/utf8"
)

const responseCharacterLimit = 20000

// fitResponse also runs after callers add lifecycle or timeout notes.
func fitResponse(out Response) (Response, error) {
	if fitsResponse(out) {
		return out, nil
	}
	if len(out.Body) > 0 {
		root, err := parseResponseJSON(out.Body)
		if err != nil {
			return Response{}, err
		}
		for target := largestResponseArray(root, schemaSet{out.schema}); target.node != nil; target = largestResponseArray(root, schemaSet{out.schema}) {
			items := target.node.array
			// A prefix fits only if its own encoding does, and that encoding
			// grows with every item, so bisection bounds the candidates.
			longest := sort.Search(len(items), func(keep int) bool {
				prefix := responseNode{kind: '[', array: items[:keep+1]}
				return utf8.RuneCount(prefix.appendJSON(nil)) > responseCharacterLimit
			})
			// Opaque cursor lengths can make smaller prefixes larger on the
			// wire. Inspect prefixes in descending order rather than assuming
			// response size is monotonic.
			for keep := min(longest, len(items)-1); keep >= 0; keep-- {
				target.node.array = items[:keep]
				candidate := trimmedResponse(out, root, target)
				if fitsResponse(candidate) {
					return candidate, nil
				}
			}
			// Even an empty largest array did not fit. Keep its omissions and
			// continue with the next largest array before falling back to text.
			target.node.array = items[:0]
			out = trimmedResponse(out, root, target)
		}
		// The text fallback is built only from the already-filtered body.
		delete(root.object, "next_cursor")
		out.BodyText, out.Body = string(root.appendJSON(nil)), nil
		out.NextCursor = ""
	}
	out.Truncated = true
	text := []rune(out.BodyText)
	out.BodyText = ""
	if !fitsResponse(out) {
		return Response{}, &ResponseError{"RESPONSE_TOO_LARGE", "API response metadata exceeds the output budget; use narrower filters"}
	}
	lo, hi := 0, len(text)
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		out.BodyText = string(text[:mid])
		if fitsResponse(out) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	out.BodyText = string(text[:lo])
	return out, nil
}

func fitsResponse(out Response) bool {
	raw, err := json.Marshal(out)
	return err == nil && utf8.RuneCount(raw) <= responseCharacterLimit
}

type responseArray struct {
	node *responseNode
	// schemas and possible are the items' declaring and possible schemas
	// (filterResponseNode).
	schemas, possible schemaSet
	size              int
	total             int
}

func largestResponseArray(root *responseNode, schemas schemaSet) responseArray {
	best := responseArray{}
	var walk func(*responseNode, schemaSet, schemaSet) int
	walk = func(n *responseNode, candidates, possibleCandidates schemaSet) int {
		active := candidates.expand(n, true)
		possible := possibleCandidates.expand(n, false)
		size := utf8.RuneCount(n.scalar)
		switch n.kind {
		case '{':
			size = 2
			for _, key := range slices.Sorted(maps.Keys(n.object)) {
				child := n.object[key]
				childSchemas, _ := active.property(key)
				possibleChildren, _ := possible.property(key)
				encoded, _ := json.Marshal(key)
				size += utf8.RuneCount(encoded) + 2 + walk(child, childSchemas, possibleChildren)
			}
			if len(n.object) > 0 {
				size--
			}
		case '[':
			size = 2
			var items, possibleItems schemaSet
			for _, schema := range active {
				if schema.Items != nil {
					items = append(items, schema.Items)
				}
			}
			for _, schema := range possible {
				if schema.Items != nil {
					possibleItems = append(possibleItems, schema.Items)
				}
			}
			for _, child := range n.array {
				size += 1 + walk(child, items, possibleItems)
			}
			if len(n.array) > 0 {
				size--
			}
			if len(n.array) > 0 && size > best.size {
				best = responseArray{node: n, schemas: items, possible: possibleItems, size: size, total: len(n.array)}
			}
		}
		return size
	}
	walk(root, schemas, schemas)
	return best
}

func trimmedResponse(out Response, root *responseNode, target responseArray) Response {
	kept := len(target.node.array)
	out.Truncated = true
	out.OmittedItems += target.total - kept
	cursor := ""
	if kept > 0 {
		last := target.node.array[kept-1]
		declared := false
		redacted := false
		for _, schema := range target.schemas.expand(last, true) {
			declared = declared || schema.Properties["cursor"] != nil
		}
		// As in filterResponseNode, any schema the item may belong to can
		// redact the cursor.
		fields, _ := target.possible.expand(last, false).property("cursor")
		for _, part := range fields.expand(last.object["cursor"], false) {
			redacted = redacted || redacts(part)
		}
		if declared && !redacted {
			cursor = nodeString(last.object["cursor"])
		}
	}
	out.NextCursor = cursor
	if cursor == "" {
		delete(root.object, "next_cursor")
		note := "A response item exceeded the output budget; use narrower filters."
		if kept > 0 {
			note = fmt.Sprintf("Repeat the call with limit set to %d and the same cursor.", kept)
		}
		out.Notes = append(append([]string(nil), out.Notes...), note)
	} else if root.kind == '{' && root.object["next_cursor"] != nil {
		encoded, _ := json.Marshal(cursor)
		root.object["next_cursor"] = &responseNode{kind: '"', scalar: encoded}
	}
	out.Body = root.appendJSON(nil)
	return out
}
