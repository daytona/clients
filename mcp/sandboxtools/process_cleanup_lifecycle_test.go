// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func terminalProcessListFixture(count int) string {
	var wire strings.Builder
	wire.WriteString(`{"items":[`)
	for i := range count {
		if i > 0 {
			wire.WriteByte(',')
		}
		timestamp := time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)
		fmt.Fprintf(&wire, `{"id":"p%03d","kind":"exec","state":"terminal","reason":"exited",`+
			`"name":"mcp-%032x","createdAt":%q,"exitedAt":%q,"truncatedHead":false}`, i, i, timestamp, timestamp)
	}
	wire.WriteString(`]}`)
	return wire.String()
}

func TestProcessCleanup_whenPartialReadHasEnoughLaterFinishesDeletesOnlyRankedRecords(t *testing.T) {
	// Given
	wire := terminalProcessListFixture(102)
	daemon := &processListReaderDaemon{body: func() io.Reader {
		return io.MultiReader(strings.NewReader(strings.TrimSuffix(wire, `]}`)+","),
			scanErrorReader{err: ErrBodyLimit})
	}}
	state := NewState(StateConfig{})
	defer state.Close()
	c := &call{state: state, env: Env{Daemon: daemon}}
	// When
	err := c.cleanupProcesses(t.Context(), DoOptions{Quiet: true})
	// Then
	require.NoError(t, err)
	require.Equal(t, []string{
		"GET /processes?kind=exec&state=terminal", "DELETE /processes/p000", "DELETE /processes/p001",
	}, daemon.requests)
}

func TestProcessResult_whenReleasedConcurrentlyRunsCleanupOnceWithSeparateDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		wire := terminalProcessListFixture(101)
		daemon := &processListReaderDaemon{body: func() io.Reader { return strings.NewReader(wire) }}
		state := NewState(StateConfig{})
		defer state.Close()
		c := &call{state: state, env: Env{Daemon: daemon}}
		var releases atomic.Int32
		result := c.processResult(t.Context(), textResult("complete").withRelease(func() { releases.Add(1) }))
		require.Empty(t, daemon.requests)
		// When
		var callers sync.WaitGroup
		for range 10 {
			callers.Go(result.Release)
		}
		callers.Wait()
		synctest.Wait()
		// Then
		require.EqualValues(t, 1, releases.Load())
		require.Equal(t, []string{"GET /processes?kind=exec&state=terminal", "DELETE /processes/p000"}, daemon.requests)
		require.False(t, c.delivered)
	})
}

func TestProcessOwnership_whenNameIsNotExactReservedShape(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"mcp-" + strings.Repeat("0", 32), true},
		{"mcp-" + strings.Repeat("abcdef01", 4), true},
		{"mcp-server", false},
		{"MCP-" + strings.Repeat("0", 32), false},
		{"mcp-" + strings.Repeat("A", 32), false},
		{"mcp-" + strings.Repeat("0", 31), false},
		{"mcp-" + strings.Repeat("0", 33), false},
		{"mcp-" + strings.Repeat("0", 31) + "-", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given / When
			owned := ownsProcessName(tc.name)
			// Then
			require.Equal(t, tc.want, owned)
		})
	}
}
