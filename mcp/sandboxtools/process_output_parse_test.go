// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestProcessLogs_whenFramesAreTinyBoundsParsedPages(t *testing.T) {
	// Given: a running process whose output arrives in one-byte frames with
	// long cursors, an ever-advancing stream of large pages.
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	type frame struct {
		Cursor    string `json:"cursor"`
		Channel   string `json:"channel"`
		Data      string `json:"data"`
		Timestamp int64  `json:"timestamp"`
	}
	pad := strings.Repeat("c", 200)
	pages := 0
	daemon.Handle("GET /processes/{id}/logs", func(w http.ResponseWriter, _ *http.Request) {
		pages++
		frames := make([]frame, 5000)
		for i := range frames {
			frames[i] = frame{Cursor: fmt.Sprintf("%s-%d-%d", pad, pages, i), Channel: "stdout", Data: "eA==", Timestamp: 1}
		}
		page, err := json.Marshal(struct {
			Frames        []frame `json:"frames"`
			Next          string  `json:"nextCursor"`
			EOF           bool    `json:"eof"`
			TruncatedHead bool    `json:"truncatedHead"`
		}{Frames: frames, Next: frames[len(frames)-1].Cursor})
		assert.NoError(t, err)
		w.Header().Set("Content-Type", "application/json")
		_, err = w.Write(page)
		assert.NoError(t, err)
	})
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	defer state.Close()
	raw, err := json.Marshal(map[string]string{"process_id": id})
	require.NoError(t, err)
	// When
	result := sandboxtools.Run(t.Context(), state, sandboxtools.Env{
		SandboxID: "sandbox", Daemon: daemon, Grant: sandboxtools.Grant{Exec: true},
	}, "sandbox_process_logs", raw, nil)
	defer result.Release()
	// Then: the call stops after about 32 MiB of pages (each page is a little
	// over 1 MiB), not after 8 MiB of one-byte output, and says where to resume.
	require.False(t, result.Tool.IsError, fileResultText(t, result))
	require.LessOrEqual(t, pages, 40, "pages read: "+strconv.Itoa(pages))
	require.NotEmpty(t, outputHeader(fileResultText(t, result), "next_cursor"))
}
