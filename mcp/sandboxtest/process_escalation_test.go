// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSignalEscalatesAfterGracePeriod(t *testing.T) {
	for _, test := range []struct {
		name   string
		fields string
		signal string
	}{
		{"default kill", "", "SIGKILL"},
		{"explicit interrupt", `,"escalateTo":"SIGINT"`, "SIGINT"},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := New(t)
			synctest.Test(t, func(t *testing.T) {
				// Given
				defer d.Close()
				id := d.PutProcess(Process{})
				request := httptest.NewRequestWithContext(t.Context(), "POST", "/processes/"+id+"/signals",
					strings.NewReader(`{"signal":"SIGUSR1","escalateAfterMs":100`+test.fields+`}`))
				request.Header.Set("Content-Type", "application/json")
				writer := httptest.NewRecorder()
				// When
				d.serveHTTP(writer, request)
				// Then
				require.Equal(t, 204, writer.Code)
				time.Sleep(99 * time.Millisecond)
				synctest.Wait()
				process, found := d.Process(id)
				require.True(t, found)
				require.Equal(t, "running", process.State)
				time.Sleep(time.Millisecond)
				synctest.Wait()
				process, found = d.Process(id)
				require.True(t, found)
				require.Equal(t, "terminal", process.State)
				require.Equal(t, "signaled", process.Reason)
				require.Equal(t, test.signal, process.Signal)
			})
		})
	}
}

func TestSignalEscalationPreservesEarlierExit(t *testing.T) {
	d := New(t)
	synctest.Test(t, func(t *testing.T) {
		// Given
		defer d.Close()
		id := d.PutProcess(Process{})
		request := httptest.NewRequestWithContext(t.Context(), "POST", "/processes/"+id+"/signals",
			strings.NewReader(`{"signal":"SIGUSR1","escalateAfterMs":100}`))
		request.Header.Set("Content-Type", "application/json")
		writer := httptest.NewRecorder()
		d.serveHTTP(writer, request)
		require.Equal(t, 204, writer.Code)
		d.FinishProcess(id, ExitResult{Reason: "exited"})
		// When
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		// Then
		process, found := d.Process(id)
		require.True(t, found)
		require.Equal(t, "exited", process.Reason)
		require.Empty(t, process.Signal)
	})
}

func TestSignalEscalationStopsAtDaemonClose(t *testing.T) {
	d := New(t)
	synctest.Test(t, func(t *testing.T) {
		// Given
		id := d.PutProcess(Process{})
		request := httptest.NewRequestWithContext(t.Context(), "POST", "/processes/"+id+"/signals",
			strings.NewReader(`{"signal":"SIGUSR1","escalateAfterMs":600000}`))
		request.Header.Set("Content-Type", "application/json")
		writer := httptest.NewRecorder()
		d.serveHTTP(writer, request)
		require.Equal(t, 204, writer.Code)
		start := time.Now()
		// When
		d.Close()
		// Then
		require.Equal(t, start, time.Now(), "shutdown must cancel the grace timer instead of waiting for it")
		process, found := d.Process(id)
		require.True(t, found)
		require.Equal(t, "running", process.State)
	})
}
