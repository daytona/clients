// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/daytona/clients/cli/gen/api"
)

func TestFileLinkRejectsMalformedSigningResponse(t *testing.T) {
	for _, payload := range []string{
		`{}`, `null`, `{"url":"/relative","signature":"sig","expires_at":"2030-01-01T00:00:00Z"}`,
		`{"url":"https://files.example/link","expires_at":"2030-01-01T00:00:00Z"}`,
		`{"url":"https://files.example/link","signature":"sig"}`,
	} {
		t.Run(payload, func(t *testing.T) {
			// Given: a successful signing response violates the signed-file contract.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sandboxes/s1":
					_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
				case "/sandboxes/s1/files/sign":
					_, _ = io.WriteString(w, payload)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "/file"})
			// Then: no successful tool output contains an unusable curl command.
			require.True(t, result.IsError)
			require.Nil(t, result.StructuredContent)
		})
	}
}

func TestSearchPreservesNamesThatResembleRawBase58IDs(t *testing.T) {
	// Given: the name is a base58-encoded 16-byte value, but not a canonical ID form.
	name := "1111111111111111"
	runtime := testRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"sandboxes":[{"id":"s1","name":%q,"class":"linux","status":"running"}],"total":1,"total_relation":"eq"}`, name)
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_list"], map[string]any{"query": name})
	// Then.
	require.False(t, result.IsError)
	out := projectOutput[listOutput](t, result.StructuredContent)
	require.Len(t, out.Sandboxes, 1)
	require.Equal(t, "s1", out.Sandboxes[0].ID)
	require.True(t, matchesList(gen.SandboxListItem{Id: "s1", Name: name}, listInput{Query: name}))
}
