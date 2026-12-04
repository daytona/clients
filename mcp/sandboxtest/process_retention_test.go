// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestTerminalRecordAndLogsExpireAtTenMinutes(t *testing.T) {
	for _, test := range []struct {
		name     string
		retain   string
		advance  time.Duration
		expected int
	}{
		{name: "before ttl", advance: 10*time.Minute - time.Nanosecond, expected: 200},
		{name: "at ttl", advance: 10 * time.Minute, expected: 404},
		{name: "explicit ttl", retain: "on_exit_ttl", advance: 10 * time.Minute, expected: 404},
		{name: "until cleanup", retain: "until_cleanup", advance: 24 * time.Hour, expected: 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			var clock atomic.Int64
			clock.Store(start.UnixNano())
			d.SetClock(func() time.Time { return time.Unix(0, clock.Load()) })
			id := d.PutProcess(sandboxtest.Process{KeepLogs: test.retain})
			d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("retained")})
			d.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
			// When
			clock.Store(start.Add(test.advance).UnixNano())
			record := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id, nil))
			logs := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs", nil))
			// Then
			require.Equal(t, test.expected, record.status)
			require.Equal(t, test.expected, logs.status)
		})
	}
}

func TestNamedProcessesDefaultToUntilCleanup(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{Name: "named"})
	d.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	d.SetClock(func() time.Time { return time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC) })
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id, nil))
	// Then
	require.Equal(t, http.StatusOK, response.status)
}
