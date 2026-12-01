// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestInProcess_whenWaitExpiresUsesVirtualTimeAndKeepsProcessRunning(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	synctest.Test(t, func(t *testing.T) {
		id := d.PutProcess(sandboxtest.Process{})
		request, err := http.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/wait?timeoutMs=11000", nil)
		require.NoError(t, err)
		started := time.Now()
		// When
		response, err := d.InProcess().Do(t.Context(), request, 1<<20, sandboxtools.DoOptions{})
		require.NoError(t, err)
		defer func() { require.NoError(t, response.Body.Close()) }()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		// Then
		require.Equal(t, 11*time.Second, time.Since(started))
		var result sandboxtest.ExitResult
		require.NoError(t, json.Unmarshal(body, &result))
		require.Equal(t, "timed_out", result.Reason)
		process, ok := d.Process(id)
		require.True(t, ok)
		require.Equal(t, "running", process.State)
		require.Len(t, d.Requests(), 1)
	})
}
