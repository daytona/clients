// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestProcessLogs_whenDaemonRepeatsFullPageRejectsCycle(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	type frame struct {
		Cursor    string `json:"cursor"`
		Channel   string `json:"channel"`
		Data      string `json:"data"`
		Timestamp int64  `json:"timestamp"`
	}
	frames := make([]frame, 5000)
	for i := range frames {
		frames[i] = frame{Cursor: fmt.Sprintf("cursor-%d", i), Channel: "stdout", Data: "eA=="}
	}
	page, err := json.Marshal(struct {
		Frames        []frame `json:"frames"`
		Next          string  `json:"nextCursor"`
		EOF           bool    `json:"eof"`
		TruncatedHead bool    `json:"truncatedHead"`
	}{Frames: frames, Next: frames[len(frames)-1].Cursor})
	require.NoError(t, err)
	pages := 0
	daemon.Handle("GET /processes/{id}/logs", func(w http.ResponseWriter, _ *http.Request) {
		pages++
		w.Header().Set("Content-Type", "application/json")
		_, writeErr := w.Write(page)
		assert.NoError(t, writeErr)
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
	// Then
	require.True(t, result.Tool.IsError)
	require.Equal(t, "INVALID_RESPONSE", result.Code)
	require.Equal(t, 2, pages)
}
