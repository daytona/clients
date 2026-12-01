// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type listedProcess struct {
	ID        string     `json:"process_id"`
	Command   string     `json:"command"`
	Status    string     `json:"status"`
	StartedAt *time.Time `json:"started_at,omitempty"`
}

type listedProcesses struct {
	Processes  []listedProcess `json:"processes"`
	NextCursor string          `json:"next_cursor"`
	Incomplete bool            `json:"incomplete"`
}

func runProcessListTest(t *testing.T, daemon *sandboxtest.Daemon, raw string) sandboxtools.Result {
	t.Helper()
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	t.Cleanup(state.Close)
	result := sandboxtools.Run(t.Context(), state, sandboxtools.Env{
		SandboxID: "sandbox", Daemon: daemon, Grant: sandboxtools.Grant{Exec: true},
	}, "sandbox_process_list", json.RawMessage(raw), nil)
	t.Cleanup(result.Release)
	return result
}

func decodeListedProcesses(t *testing.T, result sandboxtools.Result) listedProcesses {
	t.Helper()
	require.False(t, result.Tool.IsError, "%+v", result.Tool.Content)
	data, err := json.Marshal(result.Tool.StructuredContent)
	require.NoError(t, err)
	var list listedProcesses
	require.NoError(t, json.Unmarshal(data, &list))
	return list
}

func TestProcessList_whenNoArgumentsFindsNewestFinishedCommand(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	at := time.Now().Add(-time.Minute)
	daemon.PutProcess(sandboxtest.Process{ID: "old", CreatedAt: at})
	daemon.PutProcess(sandboxtest.Process{ID: "new", CreatedAt: at.Add(time.Second), ShellCommand: "finished work"})
	daemon.FinishProcess("new", sandboxtest.ExitResult{Reason: "exited"})
	daemon.PutProcess(sandboxtest.Process{ID: "system", System: true, CreatedAt: at.Add(2 * time.Second)})
	// When
	list := decodeListedProcesses(t, runProcessListTest(t, daemon, `{}`))
	// Then
	require.Len(t, list.Processes, 2)
	require.Equal(t, "new", list.Processes[0].ID)
	require.Equal(t, "finished work", list.Processes[0].Command)
	require.Equal(t, "exited", list.Processes[0].Status)
	require.Equal(t, "old", list.Processes[1].ID)
	require.Empty(t, list.NextCursor)
}

func TestProcessList_whenRunningIncludesStartingAndProvisioning(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	at := time.Now()
	for i, state := range []string{"terminal", "running", "provisioning", "starting"} {
		daemon.PutProcess(sandboxtest.Process{ID: state, State: state, CreatedAt: at.Add(time.Duration(i) * time.Second)})
	}
	// When
	list := decodeListedProcesses(t, runProcessListTest(t, daemon, `{"state":"running"}`))
	// Then
	require.Len(t, list.Processes, 3)
	require.Equal(t, "starting", list.Processes[0].Status)
	require.Nil(t, list.Processes[0].StartedAt)
	require.Equal(t, "starting", list.Processes[1].Status)
	require.Equal(t, "running", list.Processes[2].Status)
	require.Empty(t, daemon.Requests()[0].Query, "daemon's running filter would drop starting processes")
}

func TestProcessList_whenPagingUsesCreationTimeAndDescendingID(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	at := time.Now()
	for _, id := range []string{"a", "b", "c"} {
		daemon.PutProcess(sandboxtest.Process{ID: id, CreatedAt: at})
	}
	first := decodeListedProcesses(t, runProcessListTest(t, daemon, `{"limit":1}`))
	require.Equal(t, "c", first.Processes[0].ID)
	daemon.PutProcess(sandboxtest.Process{ID: "newer", CreatedAt: at.Add(time.Second)})
	raw, err := json.Marshal(map[string]string{"cursor": first.NextCursor})
	require.NoError(t, err)
	// When
	next := decodeListedProcesses(t, runProcessListTest(t, daemon, string(raw)))
	// Then
	require.Len(t, next.Processes, 2)
	require.Equal(t, "b", next.Processes[0].ID)
	require.Equal(t, "a", next.Processes[1].ID)
	require.Empty(t, next.NextCursor)
}

func TestProcessList_whenCursorMalformedMakesNoRequest(t *testing.T) {
	for _, cursor := range []string{"not-a-cursor", "e30", strings.Repeat("x", 1025)} {
		t.Run(cursor[:3], func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			// When
			result := runProcessListTest(t, daemon, `{"cursor":"`+cursor+`"}`)
			// Then
			require.Equal(t, "BAD_REQUEST", result.Code)
			require.Empty(t, daemon.Requests())
		})
	}
}

func TestProcessList_whenEscapedCommandsReducePageKeepsCursor(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	at := time.Now()
	for i := range 100 {
		daemon.PutProcess(sandboxtest.Process{ShellCommand: strings.Repeat("\x01", 200), CreatedAt: at.Add(time.Duration(i))})
	}
	// When
	result := runProcessListTest(t, daemon, `{"limit":100}`)
	// Then
	list := decodeListedProcesses(t, result)
	require.NotEmpty(t, list.Processes)
	require.Less(t, len(list.Processes), 100)
	require.NotEmpty(t, list.NextCursor)
	chars, err := sandboxtools.ResultCharacters(result.Tool)
	require.NoError(t, err)
	require.LessOrEqual(t, chars, 40000)
}
