// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/daytona/clients/cli/internal/mcp/creds"
)

func scrubUpstream(resp *http.Response, text string) string {
	if resp.Request == nil {
		return text // Synthetic responses without a credential context.
	}
	return creds.RedactTokens(resp.Request.Context(), text)
}

func scrubResponseNode(resp *http.Response, node *responseNode) {
	switch node.kind {
	case '"':
		node.scalar, _ = json.Marshal(scrubUpstream(resp, nodeString(node)))
	case '{':
		// Keys are scrubbed in sorted order, and a key that collides with an
		// earlier one after redaction gets a numbered suffix, so no member is
		// dropped and the result is deterministic.
		clean := make(map[string]*responseNode, len(node.object))
		for _, key := range slices.Sorted(maps.Keys(node.object)) {
			child := node.object[key]
			scrubResponseNode(resp, child)
			scrubbed := scrubUpstream(resp, key)
			unique := scrubbed
			for n := 2; clean[unique] != nil; n++ {
				unique = scrubbed + " #" + strconv.Itoa(n)
			}
			clean[unique] = child
		}
		node.object = clean
	case '[':
		for _, child := range node.array {
			scrubResponseNode(resp, child)
		}
	}
}
