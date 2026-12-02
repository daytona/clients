// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkingDirectory_whenGuestMetadataVaries(t *testing.T) {
	// Given
	cases := []struct {
		name, work, home, want string
		os                     OS
	}{
		{"image", "/app", "/home/user", "/app/file", OSLinux},
		{"default root", "/root", "/home/user", "/home/user/file", OSLinux},
		{"root filesystem", "/", "/home/user", "/home/user/file", OSLinux},
		{"mac launch directory", "/system", "/Users/user", "/Users/user/file", OSMacOS},
		{"Windows", `C:\app`, `C:\Users\user`, `C:\app\file`, OSWindows},
		{"Windows UNC", `\\server\share`, "", `\\server\share\file`, OSWindows},
		{"missing home", "/root", "", "", OSLinux},
		{"relative", "app", "", "", OSLinux},
		{"long", "/" + strings.Repeat("x", 299), "", "", OSLinux},
		{"newline", "/app\ninjection", "", "", OSLinux},
		{"space backtick", "/safe path`data`", "", "/safe path`data`/file", OSLinux},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := json.Marshal(struct {
				Work string `json:"workDir"`
				Home string `json:"userHomeDir"`
			}{tc.work, tc.home})
			require.NoError(t, err)
			daemon := infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
				return infoResponse(string(wire)), nil
			}}
			c := call{state: NewState(StateConfig{}), env: Env{OS: tc.os, Daemon: daemon}}
			// When
			target, resolveErr := c.resolvePath(t.Context(), guestPath("file"))
			// Then
			if tc.want == "" {
				require.Error(t, resolveErr)
			} else {
				require.NoError(t, resolveErr)
				require.Equal(t, tc.want, target)
			}
		})
	}
}

func TestActivity_whenBuildTimeCannotSupportHold(t *testing.T) {
	// Given
	for _, build := range []string{"", "unknown", "2026-10-08T23:59:59Z", "2026-10-09T00:00:00Z"} {
		t.Run(build, func(t *testing.T) {
			daemon := infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
				return infoResponse(`{"workDir":"/app","buildTime":"` + build + `"}`), nil
			}}
			env := Env{Daemon: daemon, OS: OSLinux, Hold: HoldOn, Grant: Grant{Exec: true}}
			// When
			inputs := InputsFor(t.Context(), NewState(StateConfig{}), env)
			// Then
			want := ActivityCalls
			if build == "2026-10-09T00:00:00Z" {
				want = ActivityProcess
			}
			require.Equal(t, want, inputs.Activity)
		})
	}
}

func TestInputsFor_whenRunnerHoldVaries(t *testing.T) {
	// Given
	for _, tc := range []struct {
		name string
		os   OS
		hold Hold
		want Activity
	}{
		{"linux hold", OSLinux, HoldOn, ActivityProcess},
		{"linux calls", OSLinux, HoldOff, ActivityCalls},
		{"linux unknown", OSLinux, HoldUnknown, ActivityUnknown},
		{"windows hold", OSWindows, HoldOn, ActivityProcess},
		{"macos downgrade", OSMacOS, HoldOn, ActivityCalls},
		{"macos unknown downgrade", OSMacOS, HoldUnknown, ActivityCalls},
	} {
		t.Run(tc.name, func(t *testing.T) {
			daemon := infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
				return infoResponse(`{"workDir":"/app","userHomeDir":"/home/user","buildTime":"2026-11-01T00:00:00Z"}`), nil
			}}
			// When
			inputs := InputsFor(t.Context(), NewState(StateConfig{}), Env{Daemon: daemon, OS: tc.os, Hold: tc.hold})
			// Then
			require.Equal(t, tc.want, inputs.Activity)
		})
	}
}

func TestWorkingDirectory_whenWindowsRelativePathCrossesVolumeRoot(t *testing.T) {
	// Given
	for _, tc := range []struct{ base, relative, want string }{
		{`C:\app`, `..\..\file`, `C:\file`},
		{`\\server\share\folder`, `..\..\..\file`, `\\server\share\file`},
		{"/app", `..\file`, "/file"},
		{`C:\app\folder`, `\file`, `C:\file`},
		{`\\server\share\folder`, `\file`, `\\server\share\file`},
	} {
		t.Run(tc.base, func(t *testing.T) {
			wire, err := json.Marshal(struct {
				Work string `json:"workDir"`
			}{tc.base})
			require.NoError(t, err)
			daemon := infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
				return infoResponse(string(wire)), nil
			}}
			c := call{state: NewState(StateConfig{}), env: Env{OS: OSWindows, Daemon: daemon}}
			// When
			resolved, resolveErr := c.resolvePath(t.Context(), guestPath(tc.relative))
			// Then
			require.NoError(t, resolveErr)
			require.Equal(t, tc.want, resolved)
		})
	}
}

func TestWorkingDirectory_whenPOSIXNameLooksLikeWindowsPath(t *testing.T) {
	for _, name := range []string{`\\server\share`, `C:\file`} {
		t.Run(name, func(t *testing.T) {
			// Given
			daemon := infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
				return infoResponse(`{"workDir":"/app"}`), nil
			}}
			c := call{state: NewState(StateConfig{}), env: Env{OS: OSLinux, Daemon: daemon}}
			defer c.state.Close()
			// When
			target, err := c.resolvePath(t.Context(), guestPath(name))
			// Then
			require.NoError(t, err)
			require.Equal(t, "/app/"+name, target)
		})
	}
}

func TestWorkingDirectory_whenSandboxIsStartingAsksForAnAbsolutePath(t *testing.T) {
	// Given: the quiet metadata read reports the sandbox as not running yet.
	daemon := infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
		return nil, &OutcomeError{Status: 409, Code: "SANDBOX_NOT_RUNNING", Delivery: NotDelivered}
	}}
	c := call{state: NewState(StateConfig{}), env: Env{OS: OSLinux, Daemon: daemon}}
	// When
	_, err := c.resolvePath(t.Context(), guestPath("file"))
	// Then: there is no working directory, not a sandbox failure.
	var local *localError
	require.ErrorAs(t, err, &local)
	require.Equal(t, "BAD_REQUEST", local.code)
	require.Contains(t, local.message, "give an absolute path")
}
