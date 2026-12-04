// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"slices"
)

func (n *responseNode) appendJSON(dst []byte) []byte {
	switch n.kind {
	case '{':
		dst = append(dst, '{')
		keys := make([]string, 0, len(n.object))
		for key := range n.object {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for i, key := range keys {
			if i > 0 {
				dst = append(dst, ',')
			}
			// A string always has a JSON encoding.
			encoded, _ := json.Marshal(key)
			dst = append(dst, encoded...)
			dst = append(dst, ':')
			dst = n.object[key].appendJSON(dst)
		}
		return append(dst, '}')
	case '[':
		dst = append(dst, '[')
		for i, child := range n.array {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = child.appendJSON(dst)
		}
		return append(dst, ']')
	default:
		return append(dst, n.scalar...)
	}
}
