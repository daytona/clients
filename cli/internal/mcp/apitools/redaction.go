// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"net/http"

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
		clean := make(map[string]*responseNode, len(node.object))
		for key, child := range node.object {
			scrubResponseNode(resp, child)
			clean[scrubUpstream(resp, key)] = child
		}
		node.object = clean
	case '[':
		for _, child := range node.array {
			scrubResponseNode(resp, child)
		}
	}
}
