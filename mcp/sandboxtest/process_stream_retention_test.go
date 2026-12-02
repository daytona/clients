// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

type retentionWriter struct {
	*httptest.ResponseRecorder
	evict func()
}

func (w *retentionWriter) Flush() {
	w.ResponseRecorder.Flush()
	if w.evict != nil {
		evict := w.evict
		w.evict = nil
		evict()
	}
}

func TestFollowLogsRecoversWhenRetentionAdvances(t *testing.T) {
	// Given
	d := New(t)
	id := d.PutProcess(Process{})
	d.AppendLog(id, LogFrame{Data: []byte("first")})
	floor := d.AppendLog(id, LogFrame{Data: []byte("evicted")})
	last := d.AppendLog(id, LogFrame{Data: []byte("retained")})
	writer := &retentionWriter{ResponseRecorder: httptest.NewRecorder(), evict: func() {
		d.EvictLogsThrough(id, floor)
		d.FinishProcess(id, ExitResult{})
	}}
	request := httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?follow=true&limit=1", nil)
	// When
	d.serveHTTP(writer, request)
	// Then
	body := writer.Body.String()
	require.Contains(t, body, "event: warning\n")
	require.Contains(t, body, `"firstAvailableCursor":"`+floor+`"`)
	require.Contains(t, body, `"data":"retained"`)
	require.Contains(t, body, "event: eof\nid: "+last+"\ndata: {\"cursor\":\""+last+"\"}")
	require.NotContains(t, body, "event: error\n")
}

func TestFollowLogs_whenCanceledDuringRetentionStopsRecovery(t *testing.T) {
	// Given
	d := New(t)
	id := d.PutProcess(Process{})
	d.AppendLog(id, LogFrame{Data: []byte("first")})
	floor := d.AppendLog(id, LogFrame{Data: []byte("evicted")})
	d.AppendLog(id, LogFrame{Data: []byte("retained")})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writer := &retentionWriter{ResponseRecorder: httptest.NewRecorder(), evict: func() {
		d.EvictLogsThrough(id, floor)
		d.FinishProcess(id, ExitResult{})
		cancel()
	}}
	request := httptest.NewRequestWithContext(ctx, "GET", "/processes/"+id+"/logs?follow=true&limit=1", nil)
	// When
	d.serveHTTP(writer, request)
	// Then
	require.NotContains(t, writer.Body.String(), "event: warning\n")
	require.NotContains(t, writer.Body.String(), "event: error\n")
}
