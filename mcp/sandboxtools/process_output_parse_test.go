// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// hostileDaemon serves a running process whose output arrives in one-byte
// frames with long cursors: each log request gets a page of 5,000 frames
// continuing the last, each page's frames a letter of their own. It counts
// every byte the tools read from it.
type hostileDaemon struct {
	recordPad int  // unknown members added to each process record
	floors    bool // answer every log request with a new retention floor
	inline    int  // frames in the inline page of a process create
	mu        sync.Mutex
	pages     int
	logs      int
	consumed  int64
}

func (*hostileDaemon) QuietReads() bool { return false }

func (d *hostileDaemon) page(frames int) (string, string) {
	d.mu.Lock()
	d.pages++
	number := d.pages
	d.mu.Unlock()
	data := []string{"YQ==", "Yg==", "Yw==", "ZA=="}[number%4] // a, b, c, d
	var page strings.Builder
	cursor := ""
	page.WriteString(`{"frames":[`)
	for i := range frames {
		if i > 0 {
			page.WriteByte(',')
		}
		cursor = fmt.Sprintf("%s-%d-%d", strings.Repeat("c", 200), number, i)
		fmt.Fprintf(&page, `{"cursor":%q,"channel":"stdout","data":%q,"timestamp":1}`, cursor, data)
	}
	fmt.Fprintf(&page, `],"nextCursor":%q,"eof":false,"truncatedHead":false}`, cursor)
	return page.String(), cursor
}

func (d *hostileDaemon) Do(ctx context.Context, req *http.Request, limit int64, _ DoOptions) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	status, body := http.StatusOK, `{"workDir":"/workspace"}`
	record := processRecordTestBase
	if d.recordPad > 0 {
		var pad strings.Builder
		for i := range d.recordPad {
			fmt.Fprintf(&pad, `,"x%d":0`, i)
		}
		record += pad.String()
	}
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/processes":
		status = http.StatusCreated
		page, cursor := d.page(d.inline)
		body = "{" + record + `,"lastCursor":` + fmt.Sprintf("%q", cursor) + `,"logs":` + page + "}"
	case req.URL.Path == "/processes/record":
		body = "{" + record + "}"
	case req.URL.Path == "/processes/record/logs":
		d.mu.Lock()
		d.logs++
		count := d.logs
		d.mu.Unlock()
		if d.floors {
			status = http.StatusConflict
			body = fmt.Sprintf(`{"code":"CURSOR_EXPIRED","message":"expired","firstAvailableCursor":"%0990d"}`, count)
		} else {
			body, _ = d.page(5000)
		}
	}
	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: LimitBody(io.NopCloser(&countedRead{Reader: strings.NewReader(body), daemon: d}), limit),
	}, nil
}

// countedRead counts the bytes read from a response.
type countedRead struct {
	*strings.Reader
	daemon *hostileDaemon
}

func (b *countedRead) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.daemon.mu.Lock()
	b.daemon.consumed += int64(n)
	b.daemon.mu.Unlock()
	return n, err
}

func runHostile(t *testing.T, daemon *hostileDaemon, tool, args string) string {
	t.Helper()
	state := NewState(StateConfig{})
	defer state.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	result := Run(ctx, state, Env{SandboxID: "sandbox", Daemon: daemon, Grant: Grant{Exec: true}, OS: OSLinux},
		tool, json.RawMessage(args), nil)
	defer result.Release()
	text, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.False(t, result.Tool.IsError, text.Text)
	return text.Text
}

// parseSlack covers the byte past each limited body that shows it continues.
const parseSlack = 64

func TestProcessLogs_whenFramesAreTinyBoundsParsingAndKeepsTail(t *testing.T) {
	// Given: output in one-byte frames, about 240 bytes of page JSON each.
	daemon := &hostileDaemon{}
	// When
	text := runHostile(t, daemon, "sandbox_process_logs", `{"process_id":"record"}`)
	// Then: one call parses at most the budget, says where to resume, and
	// still ends with the last 16 KiB it read.
	require.LessOrEqual(t, daemon.consumed, int64(logParseLimit+parseSlack), "pages read: %d", daemon.pages)
	header, _, _ := strings.Cut(text, "--- stdout [")
	require.Regexp(t, `(?m)^next_cursor: \S+$`, header)
	_, tail, cut := strings.Cut(text, "omitted_cursor reads it …]\n")
	require.True(t, cut, text[:min(len(text), 600)])
	tail, _, _ = strings.Cut(tail, "\n--- ")
	require.Len(t, tail, logHalf)
	require.Equal(t, strings.Repeat(tail[len(tail)-1:], 1000), tail[len(tail)-1000:], "the tail ends with the last page read")
}

func TestProcessLogs_whenDaemonKeepsMovingRetentionFloorStops(t *testing.T) {
	// Given: a daemon that answers every page read with a new retention floor.
	daemon := &hostileDaemon{floors: true}
	// When
	text := runHostile(t, daemon, "sandbox_process_logs", `{"process_id":"record"}`)
	// Then: the call follows a few floors, then stops at the last one.
	require.Equal(t, logRecoveries+1, daemon.logs)
	header, _, _ := strings.Cut(text, "--- stdout [")
	_, raw, found := strings.Cut(header, "next_cursor: ")
	require.True(t, found, header)
	raw, _, _ = strings.Cut(raw, "\n")
	cursor, err := decodeLogCursor(raw)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("%0990d", logRecoveries), cursor.Position.After)
}

func TestProcessLogs_whenRecordsAreLargeCountsThem(t *testing.T) {
	// Given: process records padded with 400,000 unknown members, about 4 MiB.
	daemon := &hostileDaemon{recordPad: 400000}
	// When
	runHostile(t, daemon, "sandbox_process_logs", `{"process_id":"record"}`)
	// Then: the records count against the call's parse budget.
	require.LessOrEqual(t, daemon.consumed, int64(logParseLimit+parseSlack*4))
}

func TestExec_whenInlinePageIsLargeCountsIt(t *testing.T) {
	// Given: a create answer whose inline page holds 40,000 one-byte frames,
	// about 10 MiB, before the pages that follow.
	daemon := &hostileDaemon{inline: 40000}
	// When
	runHostile(t, daemon, "sandbox_exec", `{"command":"yes","wait_seconds":10}`)
	// Then: the inline page counts against the call's parse budget.
	require.LessOrEqual(t, daemon.consumed, int64(logParseLimit+parseSlack*4))
}
