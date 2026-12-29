// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type logsPage struct {
	Frames []struct {
		Cursor    string `json:"cursor"`
		Channel   string `json:"channel"`
		Data      string `json:"data"`
		Timestamp int64  `json:"timestamp"`
	} `json:"frames"`
	NextCursor string `json:"nextCursor"`
	EOF        bool   `json:"eof"`
}

func TestLogPagesResumeAfterCursorWithExactBase64(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{KeepLogs: "until_cleanup"})
	first := d.AppendLog(id, sandboxtest.LogFrame{Channel: "stdout", Data: []byte{0xfb, 0xff}})
	last := d.AppendLog(id, sandboxtest.LogFrame{Channel: "stderr", Data: []byte("error")})
	d.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
	// When
	head := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?encoding=base64&limit=1", nil))
	tail := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?encoding=base64&cursor="+url.QueryEscape(first), nil))
	// Then
	var page logsPage
	require.NoError(t, json.Unmarshal(head.body, &page))
	require.Len(t, page.Frames, 1)
	require.Equal(t, "+/8=", page.Frames[0].Data)
	require.Equal(t, first, page.NextCursor)
	require.False(t, page.EOF)
	require.NoError(t, json.Unmarshal(tail.body, &page))
	require.Len(t, page.Frames, 1)
	require.Equal(t, "stderr", page.Frames[0].Channel)
	require.Equal(t, base64.StdEncoding.EncodeToString([]byte("error")), page.Frames[0].Data)
	require.Equal(t, last, page.NextCursor)
	require.True(t, page.EOF)
}

func TestTextLogsKeepSplitUTF8OnTheirChannel(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{})
	d.AppendLog(id, sandboxtest.LogFrame{Channel: "stdout", Data: []byte{0xe2, 0x82}})
	d.AppendLog(id, sandboxtest.LogFrame{Channel: "stderr", Data: []byte("other")})
	d.AppendLog(id, sandboxtest.LogFrame{Channel: "stdout", Data: []byte{0xac, 0xff}})
	d.AppendLog(id, sandboxtest.LogFrame{Channel: "stdout", Data: []byte{0xe2}})
	d.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?encoding=text", nil))
	// Then
	var page logsPage
	require.NoError(t, json.Unmarshal(response.body, &page))
	require.Len(t, page.Frames, 4)
	require.Empty(t, page.Frames[0].Data)
	require.Equal(t, "other", page.Frames[1].Data)
	require.Equal(t, "€�", page.Frames[2].Data)
	require.Empty(t, page.Frames[3].Data)
}

func TestTerminalLogFollowEmitsFramesAndEOF(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{})
	d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("output")})
	d.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?follow=true&encoding=base64", nil))
	// Then
	require.Equal(t, http.StatusOK, response.status)
	require.Equal(t, "text/event-stream", response.header.Get("Content-Type"))
	require.Contains(t, string(response.body), "event: state\n")
	require.Contains(t, string(response.body), "event: log\n")
	require.Contains(t, string(response.body), `"data":"b3V0cHV0"`)
	require.Contains(t, string(response.body), "event: eof\n")
}

func TestLogFollow_whenReconnectedWithLastEventIDResumesAfterIt(t *testing.T) {
	// Given: a stream whose events carry the cursor to resume after.
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{})
	first := d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("first")})
	d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("second")})
	d.FinishProcess(id, sandboxtest.ExitResult{})
	stream := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?follow=true", nil))
	require.Contains(t, string(stream.body), "event: log\nid: "+first+"\ndata: ")
	reconnect := httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?follow=true", nil)
	reconnect.Header.Set("Last-Event-ID", first)
	// When
	resumed := exchange(t, d, reconnect)
	// Then: only what followed the first frame is sent again.
	require.Equal(t, http.StatusOK, resumed.status)
	require.NotContains(t, string(resumed.body), `"data":"first"`)
	require.Contains(t, string(resumed.body), `"data":"second"`)
	require.Contains(t, string(resumed.body), "event: eof\nid: ")
}

func TestLogFollow_whenCursorIsSpelledWithLineBreaksAnswersTheDaemonsSpelling(t *testing.T) {
	// Given: a cursor the decoder accepts with a line break inside it.
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{})
	cursor := d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("output")})
	d.FinishProcess(id, sandboxtest.ExitResult{})
	spelled := cursor[:4] + "\r\n" + cursor[4:]
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET",
		"/processes/"+id+"/logs?follow=true&cursor="+url.QueryEscape(spelled), nil))
	// Then: every event carries the cursor as the daemon spells it.
	require.Equal(t, http.StatusOK, response.status)
	require.NotContains(t, string(response.body), "\r")
	require.Contains(t, string(response.body), "event: eof\nid: "+cursor+"\n")
}

func TestLogFollow_whenRunningProcessHasNoOutputOpensTheStream(t *testing.T) {
	// Given: a running process that has written nothing.
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// When
	response, err := d.Do(ctx, httptest.NewRequestWithContext(ctx, "GET", "/processes/"+id+"/logs?follow=true", nil),
		4<<20, sandboxtools.DoOptions{})
	// Then: the stream is open before any event, and closes when cancelled.
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	cancel()
	_, err = io.Copy(io.Discard, response.Body)
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, response.Body.Close())
}

func TestLogPages_whenLimitIsZeroReturnBadRequest(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{})
	cursor := d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("first")})
	d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("second")})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET",
		"/processes/"+id+"/logs?limit=0&cursor="+url.QueryEscape(cursor), nil))
	// Then
	require.Equal(t, http.StatusBadRequest, response.status)
	var problem struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(response.body, &problem))
	require.Equal(t, "BAD_REQUEST", problem.Code)
}
