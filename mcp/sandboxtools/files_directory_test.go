// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestWriteFile_whenRelativePathUsesSandboxDirectory(t *testing.T) {
	// Given
	for _, tc := range []struct {
		name, work, home, want string
		os                     sandboxtools.OS
	}{
		{"image", "/app", "/home/user", "/app/nested/file", sandboxtools.OSLinux},
		{"home fallback", "/root", "/home/user", "/home/user/nested/file", sandboxtools.OSLinux},
		{"macos", "/system", "/Users/user", "/Users/user/nested/file", sandboxtools.OSMacOS},
		{"windows", `C:\app`, `C:\Users\user`, `C:\app\nested\file`, sandboxtools.OSWindows},
		{"unc", `\\server\share`, "", `\\server\share\nested\file`, sandboxtools.OSWindows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			daemon := sandboxtest.New(t)
			daemon.SetInfo(sandboxtest.Info{WorkDir: tc.work, UserHomeDir: tc.home})
			state := sandboxtools.NewState(sandboxtools.StateConfig{})
			defer state.Close()
			// When
			result := sandboxtools.Run(t.Context(), state, sandboxtools.Env{
				SandboxID: "sandbox", Daemon: daemon, OS: tc.os, Grant: sandboxtools.Grant{FS: true},
			}, "sandbox_write_file", json.RawMessage(`{"path":"nested/file","content":"written"}`), nil)
			defer result.Release()
			// Then
			require.False(t, result.Tool.IsError)
			require.Equal(t, []byte("written"), daemon.File(tc.want))
			requests := daemon.Requests()
			require.Len(t, requests, 2)
			require.Equal(t, "/info", requests[0].Path)
			require.True(t, requests[0].Options.Quiet)
		})
	}
}

func TestWriteFile_whenAtomicReplacementKeepsOldHardLink(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/app/file", []byte("original"))
	daemon.LinkFile("/app/file", "/app/link")
	// When
	result := runFile(t, daemon, "sandbox_write_file", map[string]string{"path": "/app/file", "content": "new"})
	// Then
	require.False(t, result.Tool.IsError)
	require.Equal(t, []byte("new"), daemon.File("/app/file"))
	require.Equal(t, []byte("original"), daemon.File("/app/link"))
}
