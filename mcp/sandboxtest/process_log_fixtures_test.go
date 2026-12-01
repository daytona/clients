// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestLogRetention_whenHeadEvictedProvidesExclusiveRecoveryCursor(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{})
	first := d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("first")})
	second := d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("second")})
	last := d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("last")})
	d.EvictLogsThrough(id, second)
	// When
	expired := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?cursor="+url.QueryEscape(first), nil))
	recovered := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?cursor="+url.QueryEscape(second), nil))
	record := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id, nil))
	// Then
	require.Equal(t, http.StatusConflict, expired.status)
	var failure struct {
		Code                 string `json:"code"`
		FirstAvailableCursor string `json:"firstAvailableCursor"`
	}
	require.NoError(t, json.Unmarshal(expired.body, &failure))
	require.Equal(t, "CURSOR_EXPIRED", failure.Code)
	require.Equal(t, second, failure.FirstAvailableCursor)
	var page struct {
		logsPage
		FirstAvailableCursor string `json:"firstAvailableCursor"`
		TruncatedHead        bool   `json:"truncatedHead"`
	}
	require.NoError(t, json.Unmarshal(recovered.body, &page))
	require.Len(t, page.Frames, 1)
	require.Equal(t, "last", page.Frames[0].Data)
	require.Equal(t, last, page.NextCursor)
	require.True(t, page.TruncatedHead)
	require.Equal(t, second, page.FirstAvailableCursor)
	var process struct {
		TruncatedHead        bool   `json:"truncatedHead"`
		FirstAvailableCursor string `json:"firstAvailableCursor"`
		LastCursor           string `json:"lastCursor"`
	}
	require.NoError(t, json.Unmarshal(record.body, &process))
	require.True(t, process.TruncatedHead)
	require.Equal(t, second, process.FirstAvailableCursor)
	require.Equal(t, last, process.LastCursor)
}

func TestLogPageHook_whenTerminalFrameArrivesAfterSnapshotPreservesRace(t *testing.T) {
	for _, alreadyTerminal := range []bool{false, true} {
		t.Run(map[bool]string{false: "short page", true: "early eof"}[alreadyTerminal], func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			id := d.PutProcess(sandboxtest.Process{KeepLogs: "until_cleanup"})
			first := d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("first")})
			if alreadyTerminal {
				d.FinishProcess(id, sandboxtest.ExitResult{})
			}
			d.AfterLogPage(id, func() {
				d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("late")})
				d.FinishProcess(id, sandboxtest.ExitResult{})
			})
			// When
			initial := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs", nil))
			tail := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?cursor="+url.QueryEscape(first), nil))
			// Then
			var page logsPage
			require.NoError(t, json.Unmarshal(initial.body, &page))
			require.Len(t, page.Frames, 1)
			require.Equal(t, alreadyTerminal, page.EOF)
			require.NoError(t, json.Unmarshal(tail.body, &page))
			require.Len(t, page.Frames, 1)
			require.Equal(t, "late", page.Frames[0].Data)
			require.True(t, page.EOF)
		})
	}
}

func TestLogPageHook_whenCallbacksQueuedAppliesOnePerPage(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{})
	d.AfterLogPage(id, func() { d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("one")}) })
	d.AfterLogPage(id, func() { d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("two")}) })
	// When
	counts := make([]int, 0, 3)
	for range 3 {
		response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs", nil))
		var page logsPage
		require.NoError(t, json.Unmarshal(response.body, &page))
		counts = append(counts, len(page.Frames))
	}
	// Then
	require.Equal(t, []int{0, 1, 2}, counts)
}

func TestLogEncoding_whenLegacyAlphabetSelectedUsesURLSafeUnpaddedBase64(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.SetURLSafeLogBase64(true)
	id := d.PutProcess(sandboxtest.Process{})
	d.AppendLog(id, sandboxtest.LogFrame{Data: []byte{0xfb, 0xff}})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?encoding=base64", nil))
	// Then
	var page logsPage
	require.NoError(t, json.Unmarshal(response.body, &page))
	require.Len(t, page.Frames, 1)
	require.Equal(t, "-_8", page.Frames[0].Data)
}
