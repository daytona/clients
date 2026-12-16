// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkingDirectoryInvalidationDiscardsLateRefresh(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
	}{
		{"success", `{"workDir":"/before"}`, http.StatusOK},
		{"invalid directory", `{"workDir":"relative"}`, http.StatusOK},
		{"guest error", `{}`, http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: an info read is in flight before another connection invalidates it.
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			var reads atomic.Int32
			fixture := newDirectoryFixture(t, func(w http.ResponseWriter, req *http.Request) {
				if reads.Add(1) == 1 {
					close(started)
					select {
					case <-release:
						w.WriteHeader(test.status)
						_, _ = io.WriteString(w, test.body)
					case <-req.Context().Done():
					}
					return
				}
				_, _ = io.WriteString(w, `{"workDir":"/after"}`)
			})
			t.Cleanup(unblock)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _, err := fixture.runtime.fileURL(t.Context(), fileLinkInput{Sandbox: "s1", Path: "file"}, http.MethodGet)
				assert.NoError(t, err)
			}()
			<-started
			other := &Runtime{Credentials: fixture.runtime.Credentials, State: fixture.runtime.State, Workdirs: fixture.runtime.Workdirs}
			client, definitions := projectClient(t, fixture.runtime)
			call := func() *mcp.CallToolResult {
				return callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "file"})
			}
			// When: the newer read finishes before the old response arrives.
			other.forgetSandbox("s1", "s1")
			fresh := call()
			require.False(t, fresh.IsError)
			unblock()
			<-done
			result := call()
			// Then: neither late success nor late failure replaces fresh metadata.
			require.False(t, result.IsError)
			require.Equal(t, "https://files.example.test/after/file", projectOutput[fileLinkOutput](t, result.StructuredContent).URL)
			require.EqualValues(t, 2, reads.Load())
		})
	}
}
