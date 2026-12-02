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

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// tinyFrameDaemon serves a running process whose output arrives in one-byte
// frames with long cursors: each log request gets a page of 5,000 frames
// continuing the last. It counts the log page bytes the tools read.
type tinyFrameDaemon struct {
	mu       sync.Mutex
	pages    int
	consumed int64
}

func (*tinyFrameDaemon) QuietReads() bool { return false }

func (d *tinyFrameDaemon) Do(_ context.Context, req *http.Request, limit int64, _ DoOptions) (*http.Response, error) {
	var page io.Reader
	switch req.URL.Path {
	case "/processes/record":
		page = strings.NewReader("{" + processRecordTestBase + "}")
	case "/processes/record/logs":
		d.mu.Lock()
		d.pages++
		number := d.pages
		d.mu.Unlock()
		var frames strings.Builder
		cursor := ""
		for i := range 5000 {
			if i > 0 {
				frames.WriteByte(',')
			}
			cursor = fmt.Sprintf("%s-%d-%d", strings.Repeat("c", 200), number, i)
			fmt.Fprintf(&frames, `{"cursor":%q,"channel":"stdout","data":"eA==","timestamp":1}`, cursor)
		}
		page = &countedPage{Reader: strings.NewReader(`{"frames":[` + frames.String() + `],"nextCursor":"` + cursor +
			`","eof":false,"truncatedHead":false}`), daemon: d}
	default:
		page = strings.NewReader(`{"workDir":"/workspace"}`)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: LimitBody(io.NopCloser(page), limit)}, nil
}

// countedPage counts the bytes read from a log page.
type countedPage struct {
	*strings.Reader
	daemon *tinyFrameDaemon
}

func (b *countedPage) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.daemon.mu.Lock()
	b.daemon.consumed += int64(n)
	b.daemon.mu.Unlock()
	return n, err
}

func TestProcessLogs_whenFramesAreTinyBoundsParsedPages(t *testing.T) {
	// Given: output in one-byte frames, about 240 bytes of page JSON each.
	daemon := &tinyFrameDaemon{}
	state := NewState(StateConfig{})
	defer state.Close()
	raw, err := json.Marshal(map[string]string{"process_id": "record"})
	require.NoError(t, err)
	// When
	result := Run(t.Context(), state, Env{SandboxID: "sandbox", Daemon: daemon, Grant: Grant{Exec: true}},
		"sandbox_process_logs", raw, nil)
	defer result.Release()
	// Then: the pages and any tail replay read exactly the 32 MiB budget,
	// plus the byte that shows a cut page continues, and the call says where
	// to resume.
	text, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.False(t, result.Tool.IsError, text.Text)
	require.Equal(t, int64(logParseLimit+1), daemon.consumed, "pages read: %d", daemon.pages)
	header, _, _ := strings.Cut(text.Text, "--- stdout [")
	require.Regexp(t, `(?m)^next_cursor: \S+$`, header)
}
