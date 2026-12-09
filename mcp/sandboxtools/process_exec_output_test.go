// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestExec_whenCreateIncludesOutputUsesInlinePageThenFreshRecord(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	fixture.daemon.Handle("POST /processes", func(w http.ResponseWriter, r *http.Request) {
		var process sandboxtest.Process
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&process)) {
			return
		}
		id := fixture.daemon.PutProcess(process)
		cursor := fixture.daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("final output\n")})
		stale, found := fixture.daemon.Process(id)
		if !assert.True(t, found) {
			return
		}
		exit := int32(7)
		fixture.daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited", ExitCode: &exit})
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(struct {
			sandboxtest.Process
			TruncatedHead bool           `json:"truncatedHead"`
			Logs          map[string]any `json:"logs"`
		}{Process: stale, Logs: map[string]any{
			"frames": []map[string]any{{
				"cursor": cursor, "channel": "stdout", "data": base64.RawURLEncoding.EncodeToString([]byte("final output\n")),
				"timestamp": 0,
			}},
			"nextCursor": cursor, "eof": true, "truncatedHead": false,
		}}))
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "print-and-exit"})
	// Then
	require.False(t, result.Tool.IsError, fileResultText(t, result))
	header := execHeader(t, result)
	require.Equal(t, "exited", header["status"])
	require.Equal(t, "7", header["exit_code"])
	require.Contains(t, fileResultText(t, result), "final output\n")
	require.Len(t, fixture.daemon.Requests(), 3, "info, create, fresh record; inline output avoids a log request")
}

func TestExec_whenCreateCursorExpiresFindsExitedRecordWithoutRecreating(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	created := captureExec(t, fixture.daemon)
	fixture.daemon.Handle("POST /processes", func(w http.ResponseWriter, r *http.Request) {
		var process sandboxtest.Process
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&process)) {
			return
		}
		id := fixture.daemon.PutProcess(process)
		firstCursor := fixture.daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("expired")})
		fixture.daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("retained\n")})
		fixture.daemon.EvictLogsThrough(id, firstCursor)
		fixture.daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
			"code": "CURSOR_EXPIRED", "message": "retention moved", "firstAvailableCursor": firstCursor,
		}))
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "large-output"})
	// Then
	require.False(t, result.Tool.IsError, fileResultText(t, result))
	require.Equal(t, "exited", execHeader(t, result)["status"])
	require.Equal(t, "true", execHeader(t, result)["truncated_head"])
	require.Contains(t, fileResultText(t, result), "retained\n")
	require.NotContains(t, fileResultText(t, result), "expired")
	require.Len(t, created, 1)
	input := <-created
	requests := fixture.daemon.Requests()
	require.Equal(t, input.Name, requests[2].Query.Get("name"))
	require.Equal(t, base64.RawURLEncoding.EncodeToString([]byte("process-1:1")), requests[3].Query.Get("cursor"))
}

func TestExec_whenInlineOutputHitsBudgetKeepsProcessAndCursor(t *testing.T) {
	for _, idFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "id before logs", false: "id after logs"}[idFirst], func(t *testing.T) {
			// Given
			fixture := newExecFixture(t)
			frame := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 64<<10)))
			fixture.daemon.Handle("POST /processes", func(w http.ResponseWriter, r *http.Request) {
				var process sandboxtest.Process
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&process)) {
					return
				}
				id := fixture.daemon.PutProcess(process)
				w.Header().Set("Content-Type", "application/json")
				if idFirst {
					if _, err := fmt.Fprintf(w, `{"id":%q,"logs":{"frames":[`, id); err != nil {
						return
					}
				} else if _, err := fmt.Fprint(w, `{"logs":{"frames":[`); err != nil {
					return
				}
				for i := range 140 {
					comma := ""
					if i > 0 {
						comma = ","
					}
					if _, err := fmt.Fprintf(w, `%s{"cursor":"%d","channel":"stdout","timestamp":0,"data":%q}`, comma, i, frame); err != nil {
						return // The reader closes once its decoded output budget is exhausted.
					}
				}
				if _, err := fmt.Fprint(w, `]}}`); err != nil {
					return
				}
			})
			// When
			result := fixture.run(t.Context(), execToolInput{Command: "large-output"})
			// Then
			require.False(t, result.Tool.IsError, fileResultText(t, result))
			header := execHeader(t, result)
			require.Equal(t, "process-1", header["process_id"])
			require.Equal(t, "true", header["truncated"])
			require.NotEmpty(t, header["next_cursor"])
			require.NotEmpty(t, header["omitted_cursor"])
			chars, err := sandboxtools.ResultCharacters(result.Tool)
			require.NoError(t, err)
			require.LessOrEqual(t, chars, 40000)
			lookups := 0
			for _, request := range fixture.daemon.Requests() {
				if request.Method == http.MethodGet && request.Query.Has("name") {
					lookups++
				}
			}
			require.Equal(t, map[bool]int{true: 0, false: 1}[idFirst], lookups)
		})
	}
}

func TestExec_whenInlinePageExceedsWireBudgetPreservesWholeFrames(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	fixture.daemon.Handle("POST /processes", func(w http.ResponseWriter, r *http.Request) {
		var process sandboxtest.Process
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&process)) {
			return
		}
		id := fixture.daemon.PutProcess(process)
		w.Header().Set("Content-Type", "application/json")
		if _, err := fmt.Fprintf(w, `{"id":%q,"logs":{"frames":[{"cursor":"one","channel":"stdout","timestamp":0,"data":"a2VwdAo="}`,
			id); err != nil {
			return
		}
		if _, err := io.CopyN(w, repeatedFileByte(' '), 13<<20); err != nil {
			return // The response byte budget closes this intentionally unfinished page.
		}
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "run"})
	// Then
	require.False(t, result.Tool.IsError, fileResultText(t, result))
	require.Equal(t, "process-1", execHeader(t, result)["process_id"])
	require.NotEmpty(t, execHeader(t, result)["next_cursor"])
	require.Contains(t, fileResultText(t, result), "kept\n")
}

func TestExec_whenReadingOutputFailsAfterTheCreateNamesTheProcess(t *testing.T) {
	// Given: the command starts, then its record reads are malformed.
	fixture := newExecFixture(t)
	fixture.daemon.Handle("GET /processes/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, err := io.WriteString(w, `{"id":`)
		assert.NoError(t, err)
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "sleep 60", WaitSeconds: 0})
	// Then: the error names the started process, so the model reads it
	// instead of running the command again.
	text := fileResultText(t, result)
	require.True(t, result.Tool.IsError, text)
	require.Equal(t, "INVALID_RESPONSE", result.Code)
	require.True(t, result.Delivered)
	var created string
	creates := 0
	for _, request := range fixture.daemon.Requests() {
		switch {
		case request.Method == http.MethodPost && request.Path == "/processes":
			creates++
		case request.Method == http.MethodGet && strings.HasPrefix(request.Path, "/processes/"):
			created = strings.TrimPrefix(request.Path, "/processes/")
		}
	}
	require.Equal(t, 1, creates, "the command was created once")
	require.NotEmpty(t, created)
	require.Contains(t, text, "the command was started as process_id "+created+"; read it with sandbox_process_logs")
	require.True(t, strings.HasPrefix(text, "INVALID_RESPONSE: "), text)
}
