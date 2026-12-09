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

func TestFollowLogs_whenLimitZeroDrainsTerminalOutput(t *testing.T) {
	// Given
	d := New(t)
	synctest.Test(t, func(t *testing.T) {
		id := d.PutProcess(Process{})
		d.AppendLog(id, LogFrame{Data: []byte("output")})
		d.FinishProcess(id, ExitResult{})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		request := httptest.NewRequestWithContext(ctx, "GET", "/processes/"+id+"/logs?follow=true&limit=0", nil)
		writer := httptest.NewRecorder()
		// When
		d.serveHTTP(writer, request)
		// Then
		body := writer.Body.String()
		require.Contains(t, body, `"data":"output"`)
		require.Contains(t, body, "event: eof\n")
		require.Equal(t, 1, strings.Count(body, "event: state\n"))
		require.NoError(t, ctx.Err(), "follow must finish without waiting for cancellation")
	})
}
