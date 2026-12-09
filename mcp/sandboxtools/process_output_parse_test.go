// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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
	cutCreate bool // the create answers its logs before its id, past the page limit
	listPad   int  // unknown members added to the record a name lookup finds
	retention bool // the create answers a retention error of jsonLimit bytes
	waitPad   int  // a /wait round holds its timeoutMs, then answers this many bytes
	mu        sync.Mutex
	pages     int
	logs      int
	consumed  int64
	lookup    int64 // the limit the name lookup was read under
	waits     int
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
	case req.Method == http.MethodPost && req.URL.Path == "/processes" && d.retention:
		status = http.StatusConflict
		body = `{"code":"CURSOR_EXPIRED","message":"evicted","firstAvailableCursor":"floor"}`
		body += strings.Repeat(" ", jsonLimit-len(body))
	case req.URL.Path == "/processes/record/wait" && d.waitPad > 0:
		ms, err := strconv.ParseInt(req.URL.Query().Get("timeoutMs"), 10, 64)
		if err != nil {
			return nil, err
		}
		timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
		d.mu.Lock()
		d.waits++
		d.mu.Unlock()
		body = `{"reason":"timed_out"}`
		body += strings.Repeat(" ", d.waitPad-len(body))
	case req.Method == http.MethodPost && req.URL.Path == "/processes" && d.cutCreate:
		status = http.StatusCreated
		page, _ := d.page(60000)
		body = `{"logs":` + page + "," + record + "}"
	case req.Method == http.MethodPost && req.URL.Path == "/processes":
		status = http.StatusCreated
		page, cursor := d.page(d.inline)
		body = "{" + record + `,"lastCursor":` + fmt.Sprintf("%q", cursor) + `,"logs":` + page + "}"
	case req.Method == http.MethodGet && req.URL.Path == "/processes":
		if req.URL.Query().Get("name") != "" {
			// The create's name lookup, not the cleanup's listing.
			d.mu.Lock()
			d.lookup = limit
			d.mu.Unlock()
		}
		var pad strings.Builder
		for i := range d.listPad {
			fmt.Fprintf(&pad, `,"y%d":0`, i)
		}
		body = `{"items":[{` + strings.Replace(processRecordTestBase, `"id":"record"`, `"id":"record","name":`+
			fmt.Sprintf("%q", req.URL.Query().Get("name")), 1) + pad.String() + `}]}`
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
	text, isError := runHostileResult(t, daemon, tool, args)
	require.False(t, isError, text)
	return text
}

func runHostileResult(t *testing.T, daemon *hostileDaemon, tool, args string) (string, bool) {
	t.Helper()
	state := NewState(StateConfig{})
	defer state.Close()
	// Long enough that the budgets, not the call deadline, end each read, even
	// under the race detector.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	result := Run(ctx, state, Env{SandboxID: "sandbox", Daemon: daemon, Grant: Grant{Exec: true}, OS: OSLinux},
		tool, json.RawMessage(args), nil)
	defer result.Release()
	text, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	return text.Text, result.Tool.IsError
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

func TestProcessLogs_whenARecordExceedsTheRemainingBudgetStopsWithTheLastOne(t *testing.T) {
	// Given: process records of about 7 MiB, so the call's budget runs out
	// partway through one.
	daemon := &hostileDaemon{recordPad: 700000}
	// When
	text, isError := runHostileResult(t, daemon, "sandbox_process_logs", `{"process_id":"record"}`)
	// Then: the record is not read whole; the read stops where it got to,
	// with the last record it read, and says where to resume.
	require.False(t, isError, text)
	header, _, _ := strings.Cut(text, "--- stdout [")
	require.Regexp(t, `(?m)^next_cursor: \S+$`, header)
	require.LessOrEqual(t, daemon.consumed, int64(logParseLimit+parseSlack*4))
}

func TestExec_whenRecordsExceedTheBudgetAfterTheCreateKeepsTheProcess(t *testing.T) {
	// Given: a create that is answered with a full inline page, and process
	// records of about 7 MiB, so the budget runs out on a record read.
	daemon := &hostileDaemon{recordPad: 700000, inline: 1000}
	// When
	text, isError := runHostileResult(t, daemon, "sandbox_exec", `{"command":"yes","wait_seconds":0}`)
	// Then: the started command is handed over with its process_id, and
	// nothing invites running it again.
	require.False(t, isError, text)
	require.Contains(t, text, "process_id: record\n")
	require.NotContains(t, text, "call the tool again")
	require.LessOrEqual(t, daemon.consumed, int64(logParseLimit+parseSlack*4))
}

func TestExec_whenCreateIsCutChargesTheNameLookup(t *testing.T) {
	// Given: the create answers its output before its id, past the page
	// limit, so the process is found by name, and that record is padded to
	// about 30 MiB.
	daemon := &hostileDaemon{cutCreate: true, listPad: 3000000}
	// When
	text, isError := runHostileResult(t, daemon, "sandbox_exec", `{"command":"yes","wait_seconds":0}`)
	// Then: the lookup is held to what is left of the call's budget, and the
	// error says the command may have started instead of inviting a re-run.
	require.True(t, isError, text)
	require.Contains(t, text, "may have reached the sandbox")
	require.NotContains(t, text, "call the tool again")
	require.LessOrEqual(t, daemon.consumed, int64(logParseLimit+parseSlack*4))
}

func TestProcessLogs_whenTooLittleBudgetIsLeftSendsNoPageRequest(t *testing.T) {
	// Given: a read with less budget left than a daemon's answer may take.
	daemon := &hostileDaemon{floors: true}
	output, err := newProcessOutput("")
	require.NoError(t, err)
	output.parsedBytes = output.parseCeiling() - 200
	c := &call{env: Env{SandboxID: "sandbox", Daemon: daemon, OS: OSLinux}}
	// When
	err = output.requestPage(t.Context(), c, "record")
	// Then: the read stops where it is, without a request whose answer could
	// not be read within the budget.
	require.ErrorIs(t, err, errOutputStop)
	require.True(t, output.stopped)
	require.Zero(t, daemon.logs)
}

func TestFailure_afterADeliveredRequestNeverInvitesARerun(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"local", &localError{"INVALID_RESPONSE", "multiple processes matched the command's unique name"}, "INVALID_RESPONSE"},
		{"local ending in a period", &localError{"BAD_REQUEST", "cursor offset exceeds the log frame."}, "BAD_REQUEST"},
		{"size", fmt.Errorf("read: %w", ErrBodyLimit), "PAYLOAD_TOO_LARGE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, delivered := range []bool{false, true} {
				// Given
				c := &call{delivered: delivered}
				// When
				result := c.failure(tc.err)
				// Then: after a request that may have changed the sandbox, the
				// error says so; before one, it keeps its own guidance.
				content, ok := result.Tool.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				text := content.Text
				require.Equal(t, tc.code, result.Code)
				require.Equal(t, delivered, strings.Contains(text, mutationCheckHint), text)
				require.NotContains(t, text, "..")
				if delivered {
					require.NotContains(t, text, "request a smaller range")
				}
			}
		})
	}
}

func TestExec_whenTheCreateAnswersARetentionErrorChargesIt(t *testing.T) {
	// Given: the create answers a retention error of the largest size, so the
	// process is found by name.
	daemon := &hostileDaemon{retention: true}
	// When
	text := runHostile(t, daemon, "sandbox_exec", `{"command":"yes","wait_seconds":0}`)
	// Then: the error body was charged before the lookup took what was left.
	require.Contains(t, text, "process_id: record\n")
	daemon.mu.Lock()
	lookup := daemon.lookup
	daemon.mu.Unlock()
	require.NotZero(t, lookup)
	require.LessOrEqual(t, lookup, int64(logParseLimit-jsonLimit))
}

func TestProcessLogs_whenWaitAnswersAreLargeChargesThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a ten-minute wait whose /wait rounds each answer about 1 MiB.
		daemon := &hostileDaemon{waitPad: jsonLimit}
		state := NewState(StateConfig{})
		defer state.Close()
		args := json.RawMessage(`{"process_id":"record","wait_seconds":600}`)
		ctx, cancel := context.WithTimeout(t.Context(), CallDeadline("sandbox_process_logs", args, true))
		defer cancel()
		// When
		result := Run(ctx, state, Env{SandboxID: "sandbox", Daemon: daemon, Grant: Grant{Exec: true}, OS: OSLinux},
			"sandbox_process_logs", args, func(context.Context, float64, string) {})
		defer result.Release()
		// Then: the rounds count against the call's budget with its pages and
		// records, and the call still answers.
		text, ok := result.Tool.Content[0].(*mcp.TextContent)
		require.True(t, ok)
		require.False(t, result.Tool.IsError, text.Text)
		require.Equal(t, 20, daemon.waits)
		require.LessOrEqual(t, daemon.consumed, int64(logParseLimit+parseSlack*4))
	})
}

func TestProcessWait_whenAnAnswerExceedsWhatIsLeftStopsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: 100 KiB of the output budget left, and a 200 KiB wait answer.
		daemon := &hostileDaemon{waitPad: 200 << 10}
		state := NewState(StateConfig{})
		defer state.Close()
		c := &call{state: state, env: Env{SandboxID: "sandbox", Daemon: daemon, Grant: Grant{Exec: true}, OS: OSLinux}}
		output, err := newProcessOutput("")
		require.NoError(t, err)
		output.parsedBytes = output.parseCeiling() - 100<<10
		// When
		ended, err := c.waitRoundOnce(t.Context(), "record", &processWait{requested: time.Second}, output)
		// Then: the wait stops cleanly within the budget, leaving the rest to
		// the output read.
		require.NoError(t, err)
		require.True(t, ended)
		require.LessOrEqual(t, output.parsedBytes, output.parseCeiling()+parseSlack)
	})
}
