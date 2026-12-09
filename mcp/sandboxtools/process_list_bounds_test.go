// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

type processListReaderDaemon struct {
	body     func() io.Reader
	requests []string
}

func (*processListReaderDaemon) QuietReads() bool { return true }

func (d *processListReaderDaemon) Do(ctx context.Context, req *http.Request, limit int64,
	_ DoOptions,
) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.requests = append(d.requests, req.Method+" "+req.URL.String())
	return &http.Response{StatusCode: http.StatusOK, Body: LimitBody(io.NopCloser(d.body()), limit)}, nil
}

func oversizedProcessList() io.Reader {
	readers := make([]io.Reader, 0, 197)
	readers = append(readers, strings.NewReader(`{"items":[`))
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 65 {
		separator := ""
		if i > 0 {
			separator = ","
		}
		header := fmt.Sprintf(`%s{"id":"p%03d","kind":"exec","state":"terminal","reason":"exited",`+
			`"name":"mcp-%032x","createdAt":%q,"exitedAt":%q,"truncatedHead":false,"shellCommand":"`,
			separator, i, i, at.Add(time.Duration(i)*time.Second).Format(time.RFC3339),
			at.Add(time.Duration(i)*time.Second).Format(time.RFC3339))
		readers = append(readers, strings.NewReader(header), &scanRepeatReader{left: 1 << 20}, strings.NewReader(`"}`))
	}
	return io.MultiReader(append(readers, strings.NewReader(`]}`))...)
}

func TestProcessList_whenSixtyFourMiBEndsMidRecordReturnsNewestWholeRecords(t *testing.T) {
	// Given
	daemon := &processListReaderDaemon{body: oversizedProcessList}
	state := NewState(StateConfig{})
	defer state.Close()
	env := Env{Daemon: daemon, Grant: Grant{Exec: true}}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	// When
	result := Run(t.Context(), state, env, "sandbox_process_list", json.RawMessage(`{}`), nil)
	// Then
	runtime.ReadMemStats(&after)
	require.False(t, result.Tool.IsError)
	var output processListOutput
	data, err := json.Marshal(result.Tool.StructuredContent)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &output))
	require.True(t, output.Incomplete)
	require.Len(t, output.Processes, 20)
	require.Equal(t, "p062", output.Processes[0].ProcessID)
	require.Equal(t, "p043", output.Processes[19].ProcessID)
	require.Equal(t, strings.Repeat("x", 200), output.Processes[0].Command)
	require.NotEmpty(t, output.NextCursor)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(16<<20))
}

func TestProcessCleanup_whenSixtyFourMiBContainsTooFewRankedRecordsDeletesNothing(t *testing.T) {
	// Given
	daemon := &processListReaderDaemon{body: oversizedProcessList}
	var logs bytes.Buffer
	state := NewState(StateConfig{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	defer state.Close()
	c := &call{state: state, env: Env{Daemon: daemon}}
	// When
	err := c.cleanupProcesses(t.Context(), DoOptions{Quiet: true})
	// Then
	require.NoError(t, err)
	require.Equal(t, []string{"GET /processes?kind=exec&state=terminal"}, daemon.requests)
	var event struct {
		Reason string `json:"reason"`
	}
	require.NoError(t, json.Unmarshal(logs.Bytes(), &event))
	require.Equal(t, "incomplete_list", event.Reason)
}

func TestGetProcess_whenRecordExceedsEightMiBRejectsWithoutBufferingCommand(t *testing.T) {
	// Given
	daemon := &processListReaderDaemon{body: func() io.Reader {
		return io.MultiReader(strings.NewReader("{"+processRecordTestBase+`,"shellCommand":"`),
			&scanRepeatReader{left: 8 << 20}, strings.NewReader(`"}`))
	}}
	c := &call{env: Env{Daemon: daemon}}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	// When
	_, err := c.getProcess(t.Context(), "record")
	// Then
	runtime.ReadMemStats(&after)
	require.ErrorIs(t, err, ErrBodyLimit)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(1<<20))
}

func TestProcessList_whenDeadlineEndsAfterWholeRecordReturnsPartialPage(t *testing.T) {
	// Given
	daemon := &processListReaderDaemon{body: func() io.Reader {
		return io.MultiReader(strings.NewReader(`{"items":[{`+processRecordTestBase+`},`),
			scanErrorReader{err: context.DeadlineExceeded})
	}}
	state := NewState(StateConfig{})
	defer state.Close()
	// When
	result := Run(t.Context(), state, Env{Daemon: daemon, Grant: Grant{Exec: true}},
		"sandbox_process_list", json.RawMessage(`{}`), nil)
	// Then
	require.False(t, result.Tool.IsError)
	var output processListOutput
	data, err := json.Marshal(result.Tool.StructuredContent)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &output))
	require.True(t, output.Incomplete)
	require.Len(t, output.Processes, 1)
	require.Equal(t, "record", output.Processes[0].ProcessID)
	require.NotEmpty(t, output.Note)
	require.Len(t, result.Tool.Content, 1)
	text, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.JSONEq(t, string(data), text.Text)
	var textOutput processListOutput
	require.NoError(t, json.Unmarshal([]byte(text.Text), &textOutput))
	require.Equal(t, output.Note, textOutput.Note)
	chars, err := ResultCharacters(result.Tool)
	require.NoError(t, err)
	require.LessOrEqual(t, chars, resultBudget)
}
