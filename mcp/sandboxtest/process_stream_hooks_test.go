// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFollowLogs_whenHooksQueueRunsAfterEachSnapshot(t *testing.T) {
	d := New(t)
	synctest.Test(t, func(t *testing.T) {
		// Given
		id := d.PutProcess(Process{})
		d.AfterLogPage(id, func() { d.AppendLog(id, LogFrame{Data: []byte("one")}) })
		d.AfterLogPage(id, func() { d.AppendLog(id, LogFrame{Data: []byte("two")}) })
		d.AfterLogPage(id, func() { d.FinishProcess(id, ExitResult{}) })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		writer := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(ctx, "GET", "/processes/"+id+"/logs?follow=true&limit=1", nil)
		// When
		d.serveHTTP(writer, request)
		// Then
		body := writer.Body.String()
		require.Equal(t, 2, strings.Count(body, "event: log\n"))
		require.Contains(t, body, `"data":"one"`)
		require.Contains(t, body, `"data":"two"`)
		require.Contains(t, body, "event: eof\n")
	})
}

func TestFollowLogs_whenInitialSnapshotIsTerminalRunsHookBeforeReturn(t *testing.T) {
	// Given
	d := New(t)
	id := d.PutProcess(Process{})
	d.FinishProcess(id, ExitResult{})
	called := false
	d.AfterLogPage(id, func() { called = true })
	writer := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?follow=true", nil)
	// When
	d.serveHTTP(writer, request)
	// Then
	require.True(t, called)
	require.Contains(t, writer.Body.String(), "event: eof\n")
}

func TestFollowLogs_whenRetentionRecoversRunsHookAfterSuccessfulSnapshot(t *testing.T) {
	// Given
	d := New(t)
	id := d.PutProcess(Process{})
	d.AppendLog(id, LogFrame{Data: []byte("first")})
	floor := d.AppendLog(id, LogFrame{Data: []byte("evicted")})
	d.AppendLog(id, LogFrame{Data: []byte("retained")})
	d.FinishProcess(id, ExitResult{})
	called := false
	writer := &retentionWriter{ResponseRecorder: httptest.NewRecorder(), evict: func() {
		d.EvictLogsThrough(id, floor)
		d.AfterLogPage(id, func() {
			called = true
			d.AppendLog(id, LogFrame{Data: []byte("after snapshot")})
		})
	}}
	request := httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?follow=true&limit=1", nil)
	// When
	d.serveHTTP(writer, request)
	// Then
	require.True(t, called)
	require.Contains(t, writer.Body.String(), "event: warning\n")
	require.Contains(t, writer.Body.String(), `"data":"retained"`)
	require.NotContains(t, writer.Body.String(), `"data":"after snapshot"`)
}
