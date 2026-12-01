// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestProcessCleanup_whenLongCommandFinishesLastKeepsItAndUserProcesses(t *testing.T) {
	daemon := sandboxtest.New(t)
	synctest.Test(t, func(t *testing.T) {
		// Given
		now := time.Now()
		longID := daemon.PutProcess(sandboxtest.Process{
			ID: "long", Name: fmt.Sprintf("mcp-%032x", 999), CreatedAt: now.Add(-time.Hour),
			State: "terminal", ExitedAt: now,
		})
		for i := range 100 {
			daemon.PutProcess(sandboxtest.Process{
				ID: fmt.Sprintf("short-%03d", i), Name: fmt.Sprintf("mcp-%032x", i),
				CreatedAt: now.Add(-time.Duration(200-i) * time.Second),
				State:     "terminal", ExitedAt: now.Add(-time.Duration(100-i) * time.Second),
			})
		}
		userID := daemon.PutProcess(sandboxtest.Process{
			ID: "user", Name: "mcp-server", CreatedAt: now.Add(-2 * time.Hour),
			State: "terminal", ExitedAt: now.Add(-time.Hour),
		})
		state := sandboxtools.NewState(sandboxtools.StateConfig{})
		defer state.Close()
		env := sandboxtools.Env{SandboxID: "sandbox", Daemon: daemon.InProcess(), Grant: sandboxtools.Grant{Exec: true}}
		// When
		result := sandboxtools.Run(t.Context(), state, env, "sandbox_process_list", json.RawMessage(`{}`), nil)
		result.Release()
		synctest.Wait()
		// Then
		_, longExists := daemon.Process(longID)
		_, firstShortExists := daemon.Process("short-000")
		_, userExists := daemon.Process(userID)
		require.True(t, longExists)
		require.False(t, firstShortExists)
		require.True(t, userExists)
		deletes := 0
		for _, request := range daemon.Requests() {
			if request.Method == http.MethodDelete {
				deletes++
				require.Equal(t, "/processes/short-000", request.Path)
				require.True(t, request.Options.Quiet)
			}
			if request.Query.Get("state") == "terminal" {
				require.Equal(t, "exec", request.Query.Get("kind"))
				require.True(t, request.Options.Quiet)
			}
		}
		require.Equal(t, 1, deletes)
		require.False(t, result.Delivered, "cleanup delivery must not change the completed list result")
	})
}

func TestProcessCleanup_whenExitTimesTieRequiresOneHundredStrictlyLaterFinishes(t *testing.T) {
	daemon := sandboxtest.New(t)
	synctest.Test(t, func(t *testing.T) {
		// Given
		now := time.Now()
		for i := range 102 {
			exitedAt := now
			if i == 0 {
				exitedAt = now.Add(-time.Second)
			}
			daemon.PutProcess(sandboxtest.Process{
				ID: fmt.Sprintf("process-%03d", i), Name: fmt.Sprintf("mcp-%032x", i),
				CreatedAt: now.Add(time.Duration(i)), State: "terminal", ExitedAt: exitedAt,
			})
		}
		state := sandboxtools.NewState(sandboxtools.StateConfig{})
		defer state.Close()
		env := sandboxtools.Env{SandboxID: "sandbox", Daemon: daemon.InProcess(), Grant: sandboxtools.Grant{Exec: true}}
		// When
		result := sandboxtools.Run(t.Context(), state, env, "sandbox_process_list", json.RawMessage(`{}`), nil)
		result.Release()
		synctest.Wait()
		// Then
		for i := range 102 {
			_, exists := daemon.Process(fmt.Sprintf("process-%03d", i))
			require.Equal(t, i != 0, exists)
		}
	})
}

func TestProcessCleanup_whenThousandExecCallsBurstLeavesNewestHundredAfterTrailingRun(t *testing.T) {
	fixture := newExecFixture(t)
	synctest.Test(t, func(t *testing.T) {
		// Given
		defer fixture.state.Close()
		fixture.env.Daemon = fixture.daemon.InProcess()
		ids := make([]string, 0, 1000)
		// When
		for range 1000 {
			result := fixture.run(t.Context(), execToolInput{Command: "echo done"})
			require.False(t, result.Tool.IsError, fileResultText(t, result))
			id := execHeader(t, result)["process_id"]
			ids = append(ids, id)
			fixture.daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
			result.Release()
			synctest.Wait()
			timer := time.NewTimer(9 * time.Millisecond)
			<-timer.C
		}
		timer := time.NewTimer(time.Minute)
		<-timer.C
		synctest.Wait()
		// Then
		for i, id := range ids {
			_, exists := fixture.daemon.Process(id)
			require.Equal(t, i >= 900, exists, "process %d", i)
		}
		cleanupReads, deletes := 0, 0
		for _, request := range fixture.daemon.Requests() {
			if request.Method == http.MethodDelete {
				deletes++
				require.True(t, request.Options.Quiet)
			}
			if request.Query.Get("state") == "terminal" {
				cleanupReads++
				require.Equal(t, "exec", request.Query.Get("kind"))
				require.True(t, request.Options.Quiet)
			}
		}
		require.Equal(t, 2, cleanupReads)
		require.Equal(t, 900, deletes)
	})
}

func TestProcessCleanup_whenDaemonCannotReadQuietlyHasNoTrailingRun(t *testing.T) {
	daemon := sandboxtest.New(t)
	synctest.Test(t, func(t *testing.T) {
		// Given
		daemon.SetQuietReads(false)
		state := sandboxtools.NewState(sandboxtools.StateConfig{})
		defer state.Close()
		env := sandboxtools.Env{SandboxID: "sandbox", Daemon: daemon.InProcess(), Grant: sandboxtools.Grant{Exec: true}}
		// When
		for range 3 {
			result := sandboxtools.Run(t.Context(), state, env, "sandbox_process_list", json.RawMessage(`{}`), nil)
			result.Release()
			synctest.Wait()
		}
		timer := time.NewTimer(time.Minute)
		<-timer.C
		synctest.Wait()
		// Then
		cleanups := 0
		for _, request := range daemon.Requests() {
			require.False(t, request.Options.Quiet)
			if request.Query.Get("state") == "terminal" {
				cleanups++
			}
		}
		require.Equal(t, 1, cleanups)
	})
}
