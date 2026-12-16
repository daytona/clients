// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/sdk-go/pkg/errors"
	"github.com/daytona/clients/sdk-go/pkg/types"
	toolbox "github.com/daytona/clients/toolbox-api-client-go"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pathIDsSandboxPrefix = "/toolbox/sandbox-a/"

// pathIDsToolbox is a loopback toolbox proxy that records every request
// target as received (WebSocket upgrades included) and answers plain requests
// with body (DELETE with an empty object).
type pathIDsToolbox struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []string
}

func newPathIDsToolbox(t *testing.T, body map[string]any) *pathIDsToolbox {
	t.Helper()
	tb := &pathIDsToolbox{}
	tb.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tb.mu.Lock()
		tb.requests = append(tb.requests, r.RequestURI)
		tb.mu.Unlock()
		if websocket.IsWebSocketUpgrade(r) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			if strings.HasSuffix(r.URL.EscapedPath(), "/connect") {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"control","status":"connected"}`))
				_, _, _ = conn.ReadMessage()
				return
			}
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
			return
		}
		if r.Method == http.MethodDelete {
			writeJSONResponse(t, w, http.StatusOK, map[string]any{})
			return
		}
		writeJSONResponse(t, w, http.StatusOK, body)
	}))
	t.Cleanup(tb.server.Close)
	return tb
}

func (tb *pathIDsToolbox) service() *ProcessService {
	cfg := toolbox.NewConfiguration()
	cfg.Servers = toolbox.ServerConfigurations{{URL: tb.server.URL + "/toolbox/sandbox-a"}}
	return NewProcessService(toolbox.NewAPIClient(cfg), nil, types.CodeLanguagePython)
}

func (tb *pathIDsToolbox) recorded() []string {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return append([]string(nil), tb.requests...)
}

// Ids that are not one path segment as given.
var pathIDsUnsafe = []string{
	"../../../sandbox-b/process/pty/x",
	"../../../../../sandbox-b/process/session/s/command/c",
	"..%2F..%2F..%2Fsandbox-b",
	"x/../../..",
	"x?follow=false",
	"x#frag",
	"a b",
}

var pathIDsRefused = []string{"", ".", "..", " ", "\u00a0", "\xff"}

// wantSegment is the expected one-segment form: every byte except
// A-Z a-z 0-9 - . _ ~ percent-encoded.
func wantSegment(id string) string {
	return strings.ReplaceAll(url.QueryEscape(id), "+", "%20")
}

func pathIDsPtyInfo(id string) map[string]any {
	return map[string]any{
		"id": id, "active": true, "cols": 100, "rows": 30, "createdAt": "2026-01-01T00:00:00Z",
		"cwd": "/", "envs": map[string]string{}, "lazyStart": false,
	}
}

func drainLogs(t *testing.T, run func(stdout, stderr chan<- string) error) error {
	t.Helper()
	stdout := make(chan string, 16)
	stderr := make(chan string, 16)
	done := make(chan error, 1)
	go func() { done <- run(stdout, stderr) }()
	timeout := time.After(10 * time.Second)
	out, errOut := (<-chan string)(stdout), (<-chan string)(stderr)
	for out != nil || errOut != nil {
		select {
		case _, ok := <-out:
			if !ok {
				out = nil
			}
		case _, ok := <-errOut:
			if !ok {
				errOut = nil
			}
		case <-timeout:
			t.Fatal("log stream did not finish")
		}
	}
	select {
	case err := <-done:
		return err
	case <-timeout:
		t.Fatal("log stream did not finish")
		return nil
	}
}

func TestConnectPtyKeepsIDInOneSegment(t *testing.T) {
	for _, id := range pathIDsUnsafe {
		t.Run(id, func(t *testing.T) {
			tb := newPathIDsToolbox(t, pathIDsPtyInfo(id))
			ctx := context.Background()

			handle, err := tb.service().ConnectPty(ctx, id)
			require.NoError(t, err)
			require.NoError(t, handle.WaitForConnection(ctx))
			_, err = handle.Resize(ctx, 100, 30)
			require.NoError(t, err)
			require.NoError(t, handle.Kill(ctx))
			require.NoError(t, handle.Disconnect())

			// resize and kill go through the generated client, which escapes with
			// url.PathEscape; both forms decode to the same id.
			assert.Equal(t, []string{
				pathIDsSandboxPrefix + "process/pty/" + wantSegment(id) + "/connect",
				pathIDsSandboxPrefix + "process/pty/" + url.PathEscape(id) + "/resize",
				pathIDsSandboxPrefix + "process/pty/" + url.PathEscape(id),
			}, tb.recorded())
		})
	}
}

func TestGetSessionCommandLogsStreamKeepsIDsInOneSegment(t *testing.T) {
	for _, id := range pathIDsUnsafe {
		t.Run(id, func(t *testing.T) {
			tb := newPathIDsToolbox(t, map[string]any{})

			err := drainLogs(t, func(stdout, stderr chan<- string) error {
				return tb.service().GetSessionCommandLogsStream(context.Background(), id, id, stdout, stderr)
			})
			require.NoError(t, err)

			escaped := wantSegment(id)
			assert.Equal(t, []string{
				pathIDsSandboxPrefix + "process/session/" + escaped + "/command/" + escaped + "/logs?follow=true",
			}, tb.recorded())
		})
	}
}

func TestToolboxReturnedIDsStayUnderSandboxPrefix(t *testing.T) {
	for _, id := range pathIDsUnsafe {
		t.Run("command id "+id, func(t *testing.T) {
			tb := newPathIDsToolbox(t, map[string]any{"cmdId": id})
			service := tb.service()
			ctx := context.Background()

			result, err := service.ExecuteSessionCommand(ctx, "s1", "echo", true, false)
			require.NoError(t, err)
			cmdID, _ := result["id"].(string)
			require.Equal(t, id, cmdID)
			require.NoError(t, drainLogs(t, func(stdout, stderr chan<- string) error {
				return service.GetSessionCommandLogsStream(ctx, "s1", cmdID, stdout, stderr)
			}))

			assert.Equal(t, []string{
				pathIDsSandboxPrefix + "process/session/s1/exec",
				pathIDsSandboxPrefix + "process/session/s1/command/" + wantSegment(id) + "/logs?follow=true",
			}, tb.recorded())
		})

		t.Run("pty id "+id, func(t *testing.T) {
			tb := newPathIDsToolbox(t, map[string]any{"sessions": []map[string]any{pathIDsPtyInfo(id)}})
			service := tb.service()
			ctx := context.Background()

			sessions, err := service.ListPtySessions(ctx)
			require.NoError(t, err)
			require.Len(t, sessions, 1)
			handle, err := service.ConnectPty(ctx, sessions[0].ID)
			require.NoError(t, err)
			require.NoError(t, handle.WaitForConnection(ctx))
			require.NoError(t, handle.Disconnect())

			assert.Equal(t, []string{
				pathIDsSandboxPrefix + "process/pty",
				pathIDsSandboxPrefix + "process/pty/" + wantSegment(id) + "/connect",
			}, tb.recorded())
		})
	}
}

func TestHandBuiltToolboxURLsRefuseUnusableIDs(t *testing.T) {
	for _, id := range pathIDsRefused {
		t.Run(id, func(t *testing.T) {
			tb := newPathIDsToolbox(t, map[string]any{})
			service := tb.service()
			ctx := context.Background()

			_, err := service.ConnectPty(ctx, id)
			assertBadRequest(t, err)
			assertBadRequest(t, drainLogs(t, func(stdout, stderr chan<- string) error {
				return service.GetSessionCommandLogsStream(ctx, id, "c1", stdout, stderr)
			}))
			assertBadRequest(t, drainLogs(t, func(stdout, stderr chan<- string) error {
				return service.GetSessionCommandLogsStream(ctx, "s1", id, stdout, stderr)
			}))
			_, err = service.GetSessionCommandLogs(ctx, id, "c1")
			assertBadRequest(t, err)
			_, err = service.GetSessionCommandLogs(ctx, "s1", id)
			assertBadRequest(t, err)
			_, err = service.CreatePty(ctx, id)
			assertBadRequest(t, err)
			if id != "" { // an empty id leaves the choice to the server
				_, err = service.CreatePtySession(ctx, id)
				assertBadRequest(t, err)
			}
			assert.Empty(t, tb.recorded())
		})
	}
}

func TestGeneratedClientCallsRefuseUnusableIDs(t *testing.T) {
	for _, id := range pathIDsRefused {
		t.Run(id, func(t *testing.T) {
			tb := newPathIDsToolbox(t, map[string]any{})
			service := tb.service()
			ctx := context.Background()
			calls := map[string]func() error{
				"CreateSession": func() error { return service.CreateSession(ctx, id) },
				"GetSession":    func() error { _, err := service.GetSession(ctx, id); return err },
				"DeleteSession": func() error { return service.DeleteSession(ctx, id) },
				"ExecuteSessionCommand": func() error {
					_, err := service.ExecuteSessionCommand(ctx, id, "echo", true, false)
					return err
				},
				"GetSessionCommand(session)": func() error { _, err := service.GetSessionCommand(ctx, id, "c1"); return err },
				"GetSessionCommand(command)": func() error { _, err := service.GetSessionCommand(ctx, "s1", id); return err },
				"GetPtySessionInfo":          func() error { _, err := service.GetPtySessionInfo(ctx, id); return err },
				"KillPtySession":             func() error { return service.KillPtySession(ctx, id) },
				"ResizePtySession": func() error {
					_, err := service.ResizePtySession(ctx, id, types.PtySize{Cols: 80, Rows: 24})
					return err
				},
			}
			for name, call := range calls {
				err := call()
				assert.True(t, stderrors.Is(err, errors.ErrBadRequest), "%s: want a 400-class error, got %v", name, err)
			}
			assert.Empty(t, tb.recorded())
		})
	}
}

func TestToolboxReturnedUnusableIDsAreRefused(t *testing.T) {
	// JSON cannot carry invalid UTF-8, so a response holds only the other refused forms.
	for _, id := range []string{"", ".", "..", " ", "\u00a0"} {
		t.Run("command id "+id, func(t *testing.T) {
			tb := newPathIDsToolbox(t, map[string]any{"cmdId": id})
			service := tb.service()
			ctx := context.Background()

			result, err := service.ExecuteSessionCommand(ctx, "s1", "echo", true, false)
			require.NoError(t, err)
			cmdID, _ := result["id"].(string)
			assertBadRequest(t, drainLogs(t, func(stdout, stderr chan<- string) error {
				return service.GetSessionCommandLogsStream(ctx, "s1", cmdID, stdout, stderr)
			}))
			_, err = service.GetSessionCommandLogs(ctx, "s1", cmdID)
			assertBadRequest(t, err)
			assert.Equal(t, []string{pathIDsSandboxPrefix + "process/session/s1/exec"}, tb.recorded())
		})

		t.Run("pty id "+id, func(t *testing.T) {
			tb := newPathIDsToolbox(t, map[string]any{"sessions": []map[string]any{pathIDsPtyInfo(id)}})
			service := tb.service()
			ctx := context.Background()

			sessions, err := service.ListPtySessions(ctx)
			require.NoError(t, err)
			require.Len(t, sessions, 1)
			_, err = service.ConnectPty(ctx, sessions[0].ID)
			assertBadRequest(t, err)
			assert.Equal(t, []string{pathIDsSandboxPrefix + "process/pty"}, tb.recorded())
		})
	}
}

func TestPathSegmentEncodesReservedCharacters(t *testing.T) {
	got, err := pathSegment("a b+/?#%~:@&=$*", "id")
	require.NoError(t, err)
	assert.Equal(t, "a%20b%2B%2F%3F%23%25~%3A%40%26%3D%24%2A", got)
}

func TestPathSegmentWhitespaceRule(t *testing.T) {
	// Python's str.isspace() set, the same in every SDK.
	space := []rune{0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x85, 0xa0, 0x1680,
		0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
		0x2028, 0x2029, 0x202f, 0x205f, 0x3000}
	refused := []string{"\u3000\u2028\t"}
	for _, r := range space {
		refused = append(refused, string(r))
	}
	for _, id := range refused {
		_, err := pathSegment(id, "id")
		assertBadRequest(t, err)
	}
	for id, want := range map[string]string{
		"\ufeff":   "%EF%BB%BF",
		"\u200b":   "%E2%80%8B",
		"\u180e":   "%E1%A0%8E",
		" x\u0085": "%20x%C2%85",
	} {
		got, err := pathSegment(id, "id")
		require.NoError(t, err, "%q", id)
		assert.Equal(t, want, got, "%q", id)
	}
}

func TestHandBuiltToolboxURLsKeepPlainIDs(t *testing.T) {
	tb := newPathIDsToolbox(t, map[string]any{})
	service := tb.service()
	ctx := context.Background()

	handle, err := service.ConnectPty(ctx, "my-pty_1.0~x")
	require.NoError(t, err)
	require.NoError(t, handle.WaitForConnection(ctx))
	require.NoError(t, handle.Disconnect())
	require.NoError(t, drainLogs(t, func(stdout, stderr chan<- string) error {
		return service.GetSessionCommandLogsStream(ctx, "sess-1", "3f2c9a1e-0b7d-4a43-9f0e-1c2d3e4f5a6b", stdout, stderr)
	}))

	assert.Equal(t, []string{
		pathIDsSandboxPrefix + "process/pty/my-pty_1.0~x/connect",
		pathIDsSandboxPrefix + "process/session/sess-1/command/3f2c9a1e-0b7d-4a43-9f0e-1c2d3e4f5a6b/logs?follow=true",
	}, tb.recorded())
}

func assertBadRequest(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	assert.True(t, stderrors.Is(err, errors.ErrBadRequest), "want a 400-class error, got %v", err)
}
