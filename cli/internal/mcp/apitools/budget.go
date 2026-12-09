// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"unicode/utf8"
)

const responseCharacterLimit = 20000

// candidateChecks bounds the trimmed responses one fitResponse call encodes
// and measures. A candidate is encoded only once a lower bound on its length
// fits, so each is at most a few times the limit long; past the bound, the
// arrays left are emptied and the response falls back to text.
const candidateChecks = 256

// fitResponse also runs after callers add lifecycle or timeout notes.
//
// It cuts the largest array to the longest prefix that fits, else empties it
// and goes on to the next largest, then falls back to text. A candidate is
// encoded only when a lower bound on its length (the metadata, the body
// outside the array and the kept items) fits, so content outside the arrays,
// however large, is never encoded once per candidate.
func fitResponse(out Response) (Response, error) {
	if fitsResponse(out) {
		return out, nil
	}
	if len(out.Body) > 0 {
		root, err := parseResponseJSON(out.Body)
		if err != nil {
			return Response{}, err
		}
		arrays, size := responseArrays(root, schemaSet{out.schema})
		pages := pageArrays(out, root)
		// A page's candidates replace next_cursor with an item's cursor or drop
		// it; another array's keep it, and the response's next_cursor too,
		// until a page has been emptied.
		cursor := nextCursorLength(root)
		size -= cursor
		// Largest first, the earlier in post-order on a tie. The largest array
		// lies inside no other, so emptying it leaves the arrays still in the
		// body as long as they were: one walk serves every step.
		order := make([]int, len(arrays))
		for i := range order {
			order[i] = i
		}
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(arrays[b].size, arrays[a].size) })
		gone := make([]bool, len(arrays))
		checks := candidateChecks
		// Measured once: trimming only adds to the metadata (a note), so these
		// stay lower bounds for every later candidate.
		envelope, envelopeWithCursor := envelopeLength(out, false), envelopeLength(out, true)
		for _, i := range order {
			if gone[i] {
				continue
			}
			target := arrays[i]
			page := pages[target.node]
			least := envelope + size
			if !page {
				least = envelopeWithCursor + size + cursor
			}
			if candidate, ok := fitArray(out, root, target, page, least, &checks); ok {
				return candidate, nil
			}
			// Even an empty array did not fit. Keep its omissions and continue
			// with the next largest array before falling back to text.
			target.node.array = target.node.array[:0]
			out = trimResponse(out, root, target, page)
			if page {
				// An emptied page dropped next_cursor.
				cursor, envelopeWithCursor = 0, envelope
			}
			for j := target.first; j < i; j++ {
				gone[j] = true
			}
			size -= target.size - 2
		}
		// The text fallback is built only from the already-filtered body.
		delete(root.object, "next_cursor")
		out.BodyText, out.Body = string(root.appendJSON(nil)), nil
		out.NextCursor = ""
	}
	out.Truncated = true
	text := []rune(out.BodyText)
	// Text that fits has at most the limit's characters: each is written as
	// one or more.
	text = text[:min(len(text), responseCharacterLimit)]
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

// fitArray returns the response with the longest prefix of target's items
// that fits, if one does. least is at most the length of any candidate's
// metadata and body with target's array empty.
func fitArray(out Response, root *responseNode, target responseArray, page bool, least int, checks *int) (Response, bool) {
	// No candidate is shorter than the metadata, the body outside this array
	// and its kept items as json.Marshal escapes them.
	floor := least - target.size
	if floor+2 > responseCharacterLimit {
		return Response{}, false
	}
	items := target.node.array
	longest, length := 0, 2
	for longest < len(items) {
		grown := length + escapedLength(items[longest].appendJSON(nil))
		if longest > 0 {
			grown++
		}
		if floor+grown > responseCharacterLimit {
			break
		}
		longest, length = longest+1, grown
	}
	// Opaque cursor lengths can make smaller prefixes larger on the wire.
	// Inspect prefixes in descending order rather than assuming response size
	// is monotonic, each from the same body.
	next, hasNext := root.object["next_cursor"]
	defer func() { target.node.array = items }()
	for keep := min(longest, len(items)-1); keep >= 0 && *checks > 0; keep-- {
		*checks--
		target.node.array = items[:keep]
		candidate := trimResponse(out, root, target, page)
		candidate.Body = root.appendJSON(nil)
		if fitsResponse(candidate) {
			return candidate, true
		}
		if hasNext {
			root.object["next_cursor"] = next
		}
	}
	return Response{}, false
}

func fitsResponse(out Response) bool {
	raw, err := json.Marshal(out)
	return err == nil && utf8.RuneCount(raw) <= responseCharacterLimit
}

// envelopeLength is at most the length of any trimmed candidate's fields
// other than its body: trimming adds counts, the truncation flag and notes,
// and removes nothing but, when it trims a page, the cursor (withCursor false).
func envelopeLength(out Response, withCursor bool) int {
	out.Body, out.BodyText, out.OmittedItems, out.Truncated = nil, "", 0, false
	if !withCursor {
		out.NextCursor = ""
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return 0
	}
	return utf8.RuneCount(raw)
}

// nextCursorLength is at least the length of root's next_cursor member, its
// separator included.
func nextCursorLength(root *responseNode) int {
	next := root.object["next_cursor"]
	if next == nil {
		return 0
	}
	return len(`,"next_cursor":`) + utf8.RuneCount(next.appendJSON(nil))
}

// escapedLength is b's length as json.Marshal writes it inside a
// json.RawMessage, which escapes <, >, &, U+2028 and U+2029 as six characters.
func escapedLength(b []byte) int {
	escaped := bytes.Count(b, []byte("<")) + bytes.Count(b, []byte(">")) + bytes.Count(b, []byte("&")) +
		bytes.Count(b, []byte("\u2028")) + bytes.Count(b, []byte("\u2029"))
	return utf8.RuneCount(b) + 5*escaped
}

type responseArray struct {
	node *responseNode
	// schemas and possible are the items' declaring and possible schemas
	// (filterResponseNode).
	schemas, possible schemaSet
	size              int
	total             int
	// first is the post-order index of the first array inside this one: the
	// arrays inside it are those from first up to its own index.
	first int
}

// responseArrays lists root's non-empty arrays in post-order with their
// encoded lengths, and returns root's encoded length. Arrays inside root's
// next_cursor are left out: every candidate replaces or removes it.
func responseArrays(root *responseNode, schemas schemaSet) ([]responseArray, int) {
	var arrays []responseArray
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
				if n == root && key == "next_cursor" {
					size += utf8.RuneCount(encoded) + 2 + utf8.RuneCount(child.appendJSON(nil))
					continue
				}
				size += utf8.RuneCount(encoded) + 2 + walk(child, childSchemas, possibleChildren)
			}
			if len(n.object) > 0 {
				size--
			}
		case '[':
			first := len(arrays)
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
				arrays = append(arrays, responseArray{node: n, schemas: items, possible: possibleItems, size: size, total: len(n.array), first: first})
			}
		}
		return size
	}
	return arrays, walk(root, schemas, schemas)
}

// trimResponse records target's array cut to its current length: the omitted
// items, the cursor to resume from and a note. It sets root's next_cursor to
// that cursor or removes it, and leaves the body to the caller.
func trimResponse(out Response, root *responseNode, target responseArray, page bool) Response {
	kept := len(target.node.array)
	out.Truncated = true
	out.OmittedItems += target.total - kept
	if !page {
		// An array inside an item pages nothing: the page's own cursor still
		// continues the listing past this page, so it stays.
		const note = "A response item exceeded the output budget; use narrower filters."
		if !slices.Contains(out.Notes, note) {
			out.Notes = append(slices.Clone(out.Notes), note)
		}
		return out
	}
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
		if !slices.Contains(out.Notes, note) {
			out.Notes = append(slices.Clone(out.Notes), note)
		}
	} else if root.kind == '{' && root.object["next_cursor"] != nil {
		encoded, _ := json.Marshal(cursor)
		root.object["next_cursor"] = &responseNode{kind: '"', scalar: encoded}
	}
	return out
}

// pageArrays is the response's page, as a set: the properties of the body
// object of a response whose schema declares next_cursor (on the last page
// the body has none). Other responses take no cursor and no limit.
func pageArrays(out Response, root *responseNode) map[*responseNode]bool {
	if root.kind != '{' {
		return nil
	}
	paged := false
	for _, schema := range (schemaSet{out.schema}).expand(root, true) {
		paged = paged || schema.Properties["next_cursor"] != nil
	}
	if !paged {
		return nil
	}
	pages := make(map[*responseNode]bool, len(root.object))
	for key, child := range root.object {
		if key != "next_cursor" {
			pages[child] = true
		}
	}
	return pages
}
