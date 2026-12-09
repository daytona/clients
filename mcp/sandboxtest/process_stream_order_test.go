// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFollowLogs_whenTerminalEmitsStateAfterAllPages(t *testing.T) {
	// Given
	d := New(t)
	id := d.PutProcess(Process{})
	for range 3 {
		d.AppendLog(id, LogFrame{Data: []byte("output")})
	}
	d.FinishProcess(id, ExitResult{})
	writer := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?follow=true&limit=1", nil)
	// When
	d.serveHTTP(writer, request)
	// Then
	var events []string
	for line := range strings.SplitSeq(writer.Body.String(), "\n") {
		if event, ok := strings.CutPrefix(line, "event: "); ok {
			events = append(events, event)
		}
	}
	require.Equal(t, []string{"log", "log", "log", "state", "eof"}, events)
}

func TestFollowLogs_whenRunningEmitsNoTerminalState(t *testing.T) {
	// Given
	d := New(t)
	id := d.PutProcess(Process{})
	d.AppendLog(id, LogFrame{Data: []byte("output")})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writer := &retentionWriter{ResponseRecorder: httptest.NewRecorder(), evict: cancel}
	request := httptest.NewRequestWithContext(ctx, "GET", "/processes/"+id+"/logs?follow=true", nil)
	// When
	d.serveHTTP(writer, request)
	// Then
	require.Contains(t, writer.Body.String(), "event: log\n")
	require.NotContains(t, writer.Body.String(), "event: state\n")
	require.NotContains(t, writer.Body.String(), "event: eof\n")
}
