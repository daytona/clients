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

func TestWorkingDirectory_whenWindowsPathIsDriveRelativeRefusesIt(t *testing.T) {
	for _, relative := range []string{`C:tmp`, `d:`, `C:..\file`} {
		t.Run(relative, func(t *testing.T) {
			// Given: a working directory on another drive's root.
			daemon := infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
				return infoResponse(`{"workDir":"E:\\app"}`), nil
			}}
			c := call{state: NewState(StateConfig{}), env: Env{OS: OSWindows, Daemon: daemon}}
			// When
			_, err := c.resolvePath(t.Context(), guestPath(relative))
			// Then: the drive's own current directory is unknown, so the path
			// is refused instead of joined to the working directory.
			var local *localError
			require.ErrorAs(t, err, &local)
			require.Equal(t, "BAD_REQUEST", local.code)
			require.Contains(t, local.message, "drive-relative")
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

func TestWorkingDirectory_whenPlatformAnswersForTheSandbox(t *testing.T) {
	notRunning := &OutcomeError{Status: 409, Code: "SANDBOX_NOT_RUNNING", Delivery: NotDelivered}
	rejected := &OutcomeError{Status: 401, Code: "UNAUTHORIZED", Delivery: NotDelivered}
	lost := &OutcomeError{Code: "CONNECTION_FAILED", Delivery: DeliveryUnknown}
	unreached := &OutcomeError{Code: "CONNECTION_FAILED", Delivery: NotDelivered}
	for _, tc := range []struct {
		name      string
		quiet     bool
		quietRead error // the quiet read's answer; nil reads the directory
		toolRead  error // the ordinary read's answer; nil reads the directory
		want      string
		wantCode  string
		wantReads int
	}{
		// A quiet read cannot wait for a starting sandbox: the ordinary read does.
		{"starting behind a quiet read", true, notRunning, nil, "/app/file", "", 2},
		{"still not running", true, notRunning, notRunning, "", "SANDBOX_NOT_RUNNING", 2},
		{"not running, ordinary read", false, nil, notRunning, "", "SANDBOX_NOT_RUNNING", 1},
		{"token rejected", false, nil, rejected, "", "UNAUTHORIZED", 1},
		// A lost connection or a timeout is no answer: there is no directory.
		{"connection lost", false, nil, lost, "", "BAD_REQUEST", 1},
		{"quiet answer, then connection lost", true, notRunning, lost, "", "BAD_REQUEST", 2},
		// A connection that never opened reached nothing: the Daytona MCP
		// answers it by refreshing the sandbox's proxy URL.
		{"connection refused before delivery", false, nil, unreached, "", "CONNECTION_FAILED", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			reads := 0
			daemon := infoDaemon{quiet: tc.quiet, read: func(_ context.Context, opts DoOptions) (*http.Response, error) {
				reads++
				answer := tc.toolRead
				if opts.Quiet {
					answer = tc.quietRead
				}
				if answer != nil {
					return nil, answer
				}
				return infoResponse(`{"workDir":"/app","userHomeDir":"/home/user"}`), nil
			}}
			c := call{state: NewState(StateConfig{}), env: Env{OS: OSLinux, Daemon: daemon}}
			// When
			target, err := c.resolvePath(t.Context(), guestPath("file"))
			// Then: the platform's answer, not "give an absolute path", so the
			// caller can resume the sandbox or refresh its token.
			require.Equal(t, tc.wantReads, reads)
			if tc.wantCode == "" {
				require.NoError(t, err)
				require.Equal(t, tc.want, target)
				return
			}
			if tc.wantCode == "BAD_REQUEST" {
				var local *localError
				require.ErrorAs(t, err, &local)
				require.Equal(t, "BAD_REQUEST", local.code)
				require.Contains(t, local.message, "give an absolute path")
				return
			}
			var outcome *OutcomeError
			require.ErrorAs(t, err, &outcome)
			require.Equal(t, tc.wantCode, outcome.Code)
		})
	}
}

func TestWorkingDirectory_whenGuestAnswerIsUnusableAsksForAnAbsolutePath(t *testing.T) {
	// Given: the guest answers the read, but with no usable directory.
	daemon := infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
		return infoResponse(`{"workDir":"relative"}`), nil
	}}
	c := call{state: NewState(StateConfig{}), env: Env{OS: OSLinux, Daemon: daemon}}
	// When
	_, err := c.resolvePath(t.Context(), guestPath("file"))
	// Then
	var local *localError
	require.ErrorAs(t, err, &local)
	require.Equal(t, "BAD_REQUEST", local.code)
	require.Contains(t, local.message, "give an absolute path")
}
