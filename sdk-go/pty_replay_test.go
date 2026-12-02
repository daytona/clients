// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

// rawWebSocket answers the handshake itself, so a test can send frames the
// websocket library will not, such as a close frame with no status.
func rawWebSocket(t *testing.T, frames ...[]byte) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				t.Error(closeErr)
			}
		}()
		writeRawWebSocket(t, buffered, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
			"Sec-WebSocket-Accept: "+base64.StdEncoding.EncodeToString(sum[:])+"\r\n\r\n")
		for _, frame := range frames {
			writeRawWebSocket(t, buffered, string(frame))
		}
		// Hold the connection open until the client closes it.
		if _, copyErr := io.Copy(io.Discard, buffered); copyErr != nil && !errors.Is(copyErr, net.ErrClosed) {
			t.Log(copyErr)
		}
	}
}

func writeRawWebSocket(t *testing.T, buffered *bufio.ReadWriter, data string) {
	t.Helper()
	if _, err := buffered.WriteString(data); err != nil {
		t.Error(err)
	}
	if err := buffered.Flush(); err != nil {
		t.Error(err)
	}
}

func binaryFrame(data string) []byte { return append([]byte{0x82, byte(len(data))}, data...) }

// closeWithoutStatus is the close frame the sandbox ends a terminal's connection with.
var closeWithoutStatus = []byte{0x88, 0x00}

func logPage(next string, eof bool, data ...string) map[string]any {
	frames := make([]any, 0, len(data))
	for i, chunk := range data {
		frames = append(frames, map[string]any{
			"cursor": next + "-" + string(rune('a'+i)), "channel": "pty", "timestamp": 1,
			"data": base64.StdEncoding.EncodeToString([]byte(chunk)),
		})
	}
	return map[string]any{"frames": frames, "nextCursor": next, "truncatedHead": false, "eof": eof}
}

func TestPTYConnectionRead_whenSandboxClosesWithoutStatus(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, binaryFrame("bye"), closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	connection, err := sandbox.PTY().Connect(t.Context(), "p")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	// When
	output, err := io.ReadAll(connection)
	// Then
	require.NoError(t, err)
	require.Equal(t, "bye", string(output))
	require.Len(t, fake.requests(), 1)
}

func TestPTYCreate_whenReplayingOutputFromStart(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /toolbox/sbx/processes":       jsonHandler(t, ptyFixture("pty")),
		"GET /toolbox/sbx/processes/p/logs": jsonHandler(t, logPage("c1", false, "early ", "prompt$ ")),
		"GET /toolbox/sbx/processes/p/attach": ptyWebSocket(t, func(socket *websocket.Conn) {
			if err := socket.Write(t.Context(), websocket.MessageBinary, []byte("live")); err != nil {
				t.Error(err)
			}
			if err := socket.Close(websocket.StatusNormalClosure, ""); err != nil {
				t.Error(err)
			}
		}),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	// When
	connection, err := sandbox.PTY().Create(t.Context(), "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	output, err := io.ReadAll(connection)
	// Then
	require.NoError(t, err)
	require.Equal(t, "early prompt$ live", string(output))
	requests := fake.requests()
	require.Len(t, requests, 3)
	require.Equal(t, "/toolbox/sbx/processes/p/logs", requests[1].Path)
	require.Equal(t, "base64", requests[1].Query.Get("encoding"))
	require.False(t, requests[1].Query.Has("cursor"))
	require.Equal(t, "/toolbox/sbx/processes/p/attach", requests[2].Path)
	require.Equal(t, "c1", requests[2].Query.Get("cursor"))
}

func TestPTYCreate_whenProcessEndsBeforeTheConnectionOpens(t *testing.T) {
	// Given: the sandbox closes at once, with no replay, for a process that already ended.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /toolbox/sbx/processes": jsonHandler(t, ptyFixture("pty")),
		"GET /toolbox/sbx/processes/p/logs": func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("cursor") {
			case "":
				writeJSON(t, w, logPage("c1", false, "first "))
			case "c1":
				writeJSON(t, w, logPage("c2", false, "second "))
			default:
				writeJSON(t, w, logPage("c3", true, "last"))
			}
		},
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	// When
	connection, err := sandbox.PTY().Create(t.Context(), "echo first second last", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	buffer := make([]byte, 64)
	n, err := connection.Read(buffer)
	require.NoError(t, err)
	require.Equal(t, "first ", string(buffer[:n]))
	n, err = connection.Read(buffer)
	require.NoError(t, err)
	require.Equal(t, "second ", string(buffer[:n]))
	// The log is read a page at a time, as the caller reads.
	require.Len(t, fake.requests(), 4)
	rest, err := io.ReadAll(connection)
	// Then
	require.NoError(t, err)
	require.Equal(t, "last", string(rest))
	requests := fake.requests()
	require.Len(t, requests, 5)
	require.Equal(t, "c1", requests[3].Query.Get("cursor"))
	require.Equal(t, "c2", requests[4].Query.Get("cursor"))
}

func TestPTYCreate_whenTailHasAnEmptyPageBeforeTheEnd(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /toolbox/sbx/processes": jsonHandler(t, ptyFixture("pty")),
		"GET /toolbox/sbx/processes/p/logs": func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("cursor") {
			case "":
				writeJSON(t, w, logPage("c1", false))
			case "c1":
				writeJSON(t, w, logPage("c2", false))
			case "c2":
				writeJSON(t, w, logPage("c3", false, "late"))
			default:
				writeJSON(t, w, logPage("c3", false))
			}
		},
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	// When
	connection, err := sandbox.PTY().Create(t.Context(), "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	output, err := io.ReadAll(connection)
	// Then: the empty page is read past, and the read stops where the cursor stops moving.
	require.NoError(t, err)
	require.Equal(t, "late", string(output))
	require.Len(t, fake.requests(), 6)
}

func TestPTYCreate_whenTailCursorsCycle(t *testing.T) {
	// Given: pages whose cursors cycle c1 -> c2 -> c1 with no end of log.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /toolbox/sbx/processes": jsonHandler(t, ptyFixture("pty")),
		"GET /toolbox/sbx/processes/p/logs": func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("cursor") {
			case "":
				writeJSON(t, w, logPage("c1", false))
			case "c1":
				writeJSON(t, w, logPage("c2", false, "a"))
			default:
				writeJSON(t, w, logPage("c1", false, "b"))
			}
		},
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// When
	connection, err := sandbox.PTY().Create(ctx, "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	output, err := io.ReadAll(connection)
	// Then: the walk ends at the repeated cursor.
	require.NoError(t, err)
	require.Equal(t, "ab", string(output))
	require.Len(t, fake.requests(), 5)
}

func TestPTYCreate_whenFirstPageHasAnEmptyNextCursor(t *testing.T) {
	// Given: a first page with no frames and an empty next cursor, and a
	// process whose output (written before the connection opened) is in the log.
	var logReads atomic.Int32
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /toolbox/sbx/processes": jsonHandler(t, ptyFixture("pty")),
		"GET /toolbox/sbx/processes/p/logs": func(w http.ResponseWriter, _ *http.Request) {
			if logReads.Add(1) == 1 {
				writeJSON(t, w, logPage("", false))
				return
			}
			writeJSON(t, w, logPage("c1", true, "written before the connection opened"))
		},
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	// When
	connection, err := sandbox.PTY().Create(t.Context(), "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	output, err := io.ReadAll(connection)
	// Then: the attach replays from the start (an empty cursor, not none), and
	// the output reaches the caller.
	require.NoError(t, err)
	require.Equal(t, "written before the connection opened", string(output))
	requests := fake.requests()
	require.Len(t, requests, 4)
	require.True(t, requests[2].Query.Has("cursor"))
	require.Empty(t, requests[2].Query.Get("cursor"))
}

func TestPTYAttach_whenCursorIsGiven(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, binaryFrame("replayed"), closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	handle, err := sandbox.Process().Connect("p")
	require.NoError(t, err)
	// When
	connection, err := handle.Attach(t.Context(), &PTYAttachOptions{Cursor: "c 7"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	output, err := io.ReadAll(connection)
	// Then: one request, with the cursor; bytes received over the connection need no log read.
	require.NoError(t, err)
	require.Equal(t, "replayed", string(output))
	requests := fake.requests()
	require.Len(t, requests, 1)
	require.Equal(t, "c 7", requests[0].Query.Get("cursor"))
}

func TestPTYAttach_whenNoCursorIsGivenItIsLiveOnly(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	handle, err := sandbox.Process().Connect("p")
	require.NoError(t, err)
	// When
	connection, err := handle.Attach(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	output, err := io.ReadAll(connection)
	// Then
	require.NoError(t, err)
	require.Empty(t, output)
	requests := fake.requests()
	require.Len(t, requests, 1)
	require.False(t, requests[0].Query.Has("cursor"))
}

func TestPTYAttach_whenCursorIsRefused(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /toolbox/sbx/processes/p/attach": ptyWebSocket(t, func(socket *websocket.Conn) {
			if err := socket.Close(websocket.StatusPolicyViolation, "invalid cursor"); err != nil {
				t.Error(err)
			}
		}),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	handle, err := sandbox.Process().Connect("p")
	require.NoError(t, err)
	connection, err := handle.Attach(t.Context(), &PTYAttachOptions{Cursor: "bogus"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	// When
	_, err = io.ReadAll(connection)
	// Then
	require.ErrorIs(t, err, ErrConnection)
	require.ErrorContains(t, err, "invalid cursor")
	require.Len(t, fake.requests(), 1)
}

func TestPTYAttach_whenGivenMoreThanOneOptions(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	sandbox := newPTYTestSandbox(t, fake.Server)
	handle, err := sandbox.Process().Connect("p")
	require.NoError(t, err)
	// When
	connection, err := handle.Attach(t.Context(), &PTYAttachOptions{}, &PTYAttachOptions{})
	// Then
	require.Nil(t, connection)
	require.ErrorIs(t, err, ErrBadRequest)
	require.Empty(t, fake.requests())
}

func TestPTYCreate_whenReplayPageIsMalformed(t *testing.T) {
	// Given
	page := logPage("c1", false)
	page["frames"] = []any{map[string]any{"cursor": "c0", "channel": "pty", "timestamp": 1, "data": "not base64!"}}
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /toolbox/sbx/processes":       jsonHandler(t, ptyFixture("pty")),
		"GET /toolbox/sbx/processes/p/logs": jsonHandler(t, page),
		"DELETE /toolbox/sbx/processes/p": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		},
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	// When
	connection, err := sandbox.PTY().Create(t.Context(), "", nil)
	// Then: the PTY is deleted, and no connection is opened.
	require.Nil(t, connection)
	require.ErrorIs(t, err, ErrBadRequest)
	requests := fake.requests()
	require.Len(t, requests, 3)
	require.Equal(t, http.MethodDelete, requests[2].Method)
}

func cursorExpired(t *testing.T, w http.ResponseWriter, firstAvailable string) {
	t.Helper()
	body := map[string]string{"code": "CURSOR_EXPIRED", "source": SourceDaemon, "message": "evicted"}
	if firstAvailable != "" {
		body["firstAvailableCursor"] = firstAvailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	writeJSON(t, w, body)
}

func TestPTYCreate_whenLogStartIsNoLongerKept(t *testing.T) {
	for _, test := range []struct {
		name, firstAvailable, socketData, logData string
		wantCursor                                bool
		want                                      string
	}{
		// keepLogs none, a process that ended before the first read: live only, as before.
		{name: "no position named", want: ""},
		{name: "first available position", firstAvailable: "f1", socketData: "kept", wantCursor: true, want: "kept"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			frames := [][]byte{}
			if test.socketData != "" {
				frames = append(frames, binaryFrame(test.socketData))
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /toolbox/sbx/processes": jsonHandler(t, ptyFixture("pty")),
				"GET /toolbox/sbx/processes/p/logs": func(w http.ResponseWriter, _ *http.Request) {
					cursorExpired(t, w, test.firstAvailable)
				},
				"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, append(frames, closeWithoutStatus)...),
			})
			sandbox := newPTYTestSandbox(t, fake.Server)
			// When
			connection, err := sandbox.PTY().Create(t.Context(), "", &PTYOptions{KeepLogs: ProcessKeepLogsNone})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, connection.Close()) })
			output, err := io.ReadAll(connection)
			// Then
			require.NoError(t, err)
			require.Equal(t, test.want, string(output))
			requests := fake.requests()
			require.Len(t, requests, 3)
			require.Equal(t, test.wantCursor, requests[2].Query.Has("cursor"))
			require.Equal(t, test.firstAvailable, requests[2].Query.Get("cursor"))
		})
	}
}

func TestPTYCreate_whenLogTailIsNoLongerKept(t *testing.T) {
	for _, test := range []struct {
		name, firstAvailable, want string
		reads                      int
	}{
		{name: "no position named", want: "", reads: 2},
		{name: "first available position", firstAvailable: "f1", want: "kept", reads: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /toolbox/sbx/processes": jsonHandler(t, ptyFixture("pty")),
				"GET /toolbox/sbx/processes/p/logs": func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Query().Get("cursor") {
					case "":
						writeJSON(t, w, logPage("c1", false))
					case "c1":
						cursorExpired(t, w, test.firstAvailable)
					default:
						writeJSON(t, w, logPage("f2", true, "kept"))
					}
				},
				"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
			})
			sandbox := newPTYTestSandbox(t, fake.Server)
			// When
			connection, err := sandbox.PTY().Create(t.Context(), "", nil)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, connection.Close()) })
			output, err := io.ReadAll(connection)
			// Then: the log tail ends normally, or moves on to the first available position.
			require.NoError(t, err)
			require.Equal(t, test.want, string(output))
			logReads := 0
			for _, request := range fake.requests() {
				if request.Path == "/toolbox/sbx/processes/p/logs" {
					logReads++
				}
			}
			require.Equal(t, test.reads, logReads)
		})
	}
}
