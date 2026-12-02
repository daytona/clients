// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestProcessOutput_whenFinalFrameArrivesAfterPageSnapshotReadsItOnce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		initial  string
	}{
		{name: "empty early eof", terminal: true},
		{name: "empty short page"},
		{name: "nonempty early eof", terminal: true, initial: "first\n"},
		{name: "nonempty short page", initial: "first\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			id := daemon.PutProcess(sandboxtest.Process{KeepLogs: "until_cleanup"})
			if tc.initial != "" {
				daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(tc.initial)})
			}
			if tc.terminal {
				daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
			}
			daemon.AfterLogPage(id, func() {
				daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("final")})
				daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
			})
			// When
			text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
			// Then
			require.Equal(t, [2]string{tc.initial + "final", ""}, outputSections(t, text))
			require.Equal(t, "exited", outputHeader(text, "status"))
			pages := 0
			for _, request := range daemon.Requests() {
				if request.Path == "/processes/"+id+"/logs" {
					pages++
				}
			}
			require.Equal(t, 2, pages)
		})
	}
}

func TestProcessLogs_byNameFollowsAProcessThatExitsDuringTheCall(t *testing.T) {
	for _, tc := range []struct {
		name string
		args string
		exit func(daemon *sandboxtest.Daemon, id string)
	}{
		{
			name: "exit after a log page",
			args: `{"process_id":"build"}`,
			exit: func(daemon *sandboxtest.Daemon, id string) {
				daemon.AfterLogPage(id, func() { daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"}) })
			},
		},
		{
			name: "exit during the wait",
			args: `{"process_id":"build","wait_seconds":10}`,
			exit: func(daemon *sandboxtest.Daemon, id string) {
				go func() {
					for !waitRequested(daemon, id) {
						time.Sleep(time.Millisecond)
					}
					daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
				}()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given: a named process, whose name the daemon releases at exit.
			daemon := sandboxtest.New(t)
			id := daemon.PutProcess(sandboxtest.Process{Name: "build", KeepLogs: "until_cleanup"})
			daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("compiled\n")})
			tc.exit(daemon, id)
			state := sandboxtools.NewState(sandboxtools.StateConfig{})
			defer state.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			// When: the caller names the process instead of giving its ID.
			result := sandboxtools.Run(ctx, state, sandboxtools.Env{
				SandboxID: "sandbox", Daemon: daemon, OS: sandboxtools.OSLinux, Grant: sandboxtools.Grant{Exec: true},
			}, "sandbox_process_logs", json.RawMessage(tc.args), nil)
			defer result.Release()
			// Then: the output and the exit are reported under the process's ID.
			text, ok := result.Tool.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.False(t, result.Tool.IsError, text.Text)
			require.Contains(t, text.Text, "process_id: "+id+"\nstatus: exited\n")
			require.Contains(t, text.Text, "compiled")
		})
	}
}

// waitRequested reports whether a /wait for the process has reached the daemon.
func waitRequested(daemon *sandboxtest.Daemon, id string) bool {
	for _, request := range daemon.Requests() {
		if request.Path == "/processes/"+id+"/wait" {
			return true
		}
	}
	return false
}
