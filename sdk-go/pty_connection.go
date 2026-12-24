// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"

	"github.com/coder/websocket"
)

// PTYConnection is a terminal's live byte stream, safe for concurrent use.
// It implements io.ReadWriteCloser. Read, Write and Close intentionally take no
// context to satisfy those interfaces: the context passed to Attach, Connect
// or Create controls their lifetime, and Client.Close cancels them too.
// Keep reading to process terminal output and connection control frames.
// Close releases the connection without killing or deleting the process.
type PTYConnection struct {
	handle    *ProcessHandle
	socket    *websocket.Conn
	scope     *requestScope
	stop      func() bool
	closeOnce sync.Once
	closeErr  error
	readMu    sync.Mutex
	reader    io.Reader
	readErr   error
	// pending holds replayed output not read yet, delivered before the socket's.
	pending []byte
	// cursor is the replay position the connection was opened with, when
	// replay is set; an empty cursor then means the start of the log.
	cursor   string
	replay   bool
	received bool
	// tail is the log position still to read after the socket closed, one
	// page per Read that needs more, while tailPending is set. tailSeen holds
	// the cursors it has read from: a repeated one ends it, as in every
	// cursor walk. tailBudget counts its pages and decoded bytes against the
	// log collection ceiling.
	tail        string
	tailPending bool
	tailSeen    map[string]bool
	tailBudget  logBudget
}

// PTYAttachOptions configures ProcessHandle.Attach. Nil selects live output only.
type PTYAttachOptions struct {
	// Cursor replays the terminal output written after this log cursor (from
	// LogPage or StreamLogs) before live output. Empty attaches live only. A
	// cursor the sandbox no longer has, or does not accept, ends the
	// connection: Read returns an ErrConnection error.
	Cursor string
}

var _ io.ReadWriteCloser = (*PTYConnection)(nil)

// Attach connects to this process's terminal. Known non-PTY kinds return
// ErrUnsupportedOperation; an ID-only handle lets the server decide.
// Without a cursor the connection carries live output only; pass at most one
// options value. The request timeout bounds opening only, while ctx and
// Client.Close bound the connection's entire lifetime. The caller must close
// the connection.
func (h *ProcessHandle) Attach(ctx context.Context, opts ...*PTYAttachOptions) (*PTYConnection, error) {
	if len(opts) > 1 {
		return nil, badRequest("Attach takes at most one PTYAttachOptions")
	}
	if len(opts) == 1 && opts[0] != nil && opts[0].Cursor != "" {
		return h.attach(ctx, opts[0].Cursor, true, nil)
	}
	return h.attach(ctx, "", false, nil)
}

// attachFromStart replays the terminal from its first output: the cursor is
// opaque, so it comes from a first-page log read, whose frames are delivered
// before the connection's. A log whose start the sandbox no longer keeps
// (ProcessKeepLogsNone drops it when the process ends) is replayed from its
// first available position, or, when there is none, the connection is live
// only, as an attach without a cursor is.
func (h *ProcessHandle) attachFromStart(ctx context.Context) (*PTYConnection, error) {
	page, err := h.LogPage(ctx, &ProcessLogsOptions{Encoding: LogEncodingBase64})
	if resume, expired := expiredCursorResume(err); expired {
		return h.attach(ctx, resume, resume != "", nil)
	}
	if err != nil {
		return nil, err
	}
	initial, err := logFrameBytes(page.Items)
	if err != nil {
		return nil, err
	}
	// An empty next cursor is still a replay position (the start of the log),
	// never a live-only attach, which would lose output written meanwhile.
	return h.attach(ctx, page.NextCursor, true, initial)
}

func (h *ProcessHandle) attach(
	ctx context.Context, cursor string, replay bool, initial []byte,
) (*PTYConnection, error) {
	switch h.kind {
	case ProcessKindExec, ProcessKindSession, ProcessKindCode:
		return nil, newSDKError(CodeUnsupportedOperation, 400, "attach is only supported for pty handles")
	case "", ProcessKindUnknown, ProcessKindPTY:
		// ID-only handles let the server validate the process kind.
	default:
		return nil, newSDKError(CodeUnsupportedOperation, 400, "attach is only supported for pty handles")
	}
	segment, err := pathSegment(h.id)
	if err != nil {
		return nil, err
	}
	scoped, err := h.sandbox.toolbox().scoped()
	if err != nil {
		return nil, err
	}
	requestCtx, scope := newRequestScope(ctx, h.sandbox.client, h.sandbox.client.config.timeout)
	scope.kick()
	base, headers, err := h.sandbox.toolbox().connectionInfo(requestCtx)
	if err != nil {
		scope.close()
		return nil, err
	}
	var query url.Values
	if replay {
		query = url.Values{"cursor": {cursor}}
	}
	endpoint, err := relativeURL(base, "/processes/"+segment+"/attach", query)
	if err != nil {
		scope.close()
		return nil, err
	}
	socket, response, err := websocket.Dial(requestCtx, endpoint, &websocket.DialOptions{
		HTTPClient: h.sandbox.client.http, HTTPHeader: headers,
	})
	if err != nil {
		failure := transportError(requestCtx, err)
		if response != nil && response.StatusCode >= http.StatusMultipleChoices && requestCtx.Err() == nil {
			failure = scoped.responseFailure(requestCtx, response, 0)
		} else if response != nil && response.Body != nil {
			closeResponse(requestCtx, response, &failure)
		}
		scope.close()
		return nil, failure
	}
	scope.pause()
	// Reader streams into the caller's buffer, so a large frame needs no whole-message allocation.
	socket.SetReadLimit(-1)
	connection := &PTYConnection{
		handle: h, socket: socket, scope: scope, pending: initial, cursor: cursor, replay: replay,
	}
	connection.stop = context.AfterFunc(requestCtx, func() { connection.closeOnce.Do(connection.closeSocket) })
	return connection, nil
}

// Read reads terminal bytes across binary and text message boundaries.
// A normal remote close returns io.EOF; abnormal closure is an SDK error.
func (c *PTYConnection) Read(data []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if len(data) == 0 {
		return 0, nil
	}
	for {
		if len(c.pending) > 0 {
			n := copy(data, c.pending)
			c.pending = c.pending[n:]
			return n, nil
		}
		if c.tailPending {
			if err := c.readTailPage(); err != nil {
				c.tailPending, c.readErr = false, err
			}
			continue
		}
		if c.readErr != nil {
			return 0, c.readErr
		}
		if n := c.readSocket(data); n > 0 {
			return n, nil
		}
	}
}

// readSocket reads the next socket bytes into data; zero means it read none
// (between messages, or a failure it recorded in readErr).
func (c *PTYConnection) readSocket(data []byte) int {
	if c.scope.ctx.Err() != nil {
		c.readErr = transportError(c.scope.ctx, c.scope.ctx.Err())
		return 0
	}
	if c.reader == nil {
		_, reader, err := c.socket.Reader(c.scope.ctx)
		if err != nil {
			c.readErr = c.readFailure(err)
			return 0
		}
		c.reader = reader
	}
	n, err := c.reader.Read(data)
	if n > 0 {
		c.received = true
	}
	if errors.Is(err, io.EOF) {
		c.reader = nil
	} else if err != nil {
		c.readErr = c.readFailure(err)
	}
	return n
}

// readFailure ends the connection. A close frame with no status is how the
// sandbox ends a terminal's connection, so it is a normal close too.
func (c *PTYConnection) readFailure(err error) error {
	status := websocket.CloseStatus(err)
	if c.scope.ctx.Err() != nil ||
		(status != websocket.StatusNormalClosure && status != websocket.StatusGoingAway &&
			status != websocket.StatusNoStatusRcvd) {
		return transportError(c.scope.ctx, err)
	}
	if c.replay && !c.received {
		// A process that ended before the connection opened gets no replay
		// over it: its output after the cursor is read from the log.
		c.tail, c.tailPending = c.cursor, true
	}
	return io.EOF
}

// readTailPage reads one page of the log tail into pending. A position the
// sandbox no longer keeps moves on to its first available one, or ends the
// log when there is none.
func (c *PTYConnection) readTailPage() error {
	if c.tailSeen == nil {
		c.tailSeen = make(map[string]bool)
	}
	if err := c.tailBudget.page(c.handle.id); err != nil {
		return err
	}
	c.tailSeen[c.tail] = true
	page, err := c.handle.LogPage(c.scope.ctx, &ProcessLogsOptions{Cursor: c.tail, Encoding: LogEncodingBase64})
	if resume, expired := expiredCursorResume(err); expired {
		c.tail, c.tailPending = resume, resume != "" && !c.tailSeen[resume]
		return nil
	}
	if err != nil {
		return err
	}
	data, err := logFrameBytes(page.Items)
	if err != nil {
		return err
	}
	if err = c.tailBudget.data(c.handle.id, len(data)); err != nil {
		return err
	}
	c.pending = data
	if page.EOF || page.NextCursor == "" || c.tailSeen[page.NextCursor] {
		c.tailPending = false
	} else {
		c.tail = page.NextCursor
	}
	return nil
}

// expiredCursorResume reports whether err is a CURSOR_EXPIRED refusal, and the
// first position the log still has (empty when it names none).
func expiredCursorResume(err error) (string, bool) {
	var sdkErr *Error
	if !errors.Is(err, ErrCursorExpired) || !errors.As(err, &sdkErr) {
		return "", false
	}
	return sdkErr.Details.FirstAvailableCursor, true
}

// logFrameBytes concatenates base64 log frames' exact bytes.
func logFrameBytes(frames []LogFrame) ([]byte, error) {
	var data []byte
	for _, frame := range frames {
		decoded, err := base64.StdEncoding.Strict().DecodeString(frame.Data)
		if err != nil {
			return nil, badRequest("response field data must be standard padded base64")
		}
		data = append(data, decoded...)
	}
	return data, nil
}

// Write sends exact bytes to the terminal, bounded by the attach context.
func (c *PTYConnection) Write(data []byte) (int, error) {
	if err := c.socket.Write(c.scope.ctx, websocket.MessageBinary, data); err != nil {
		return 0, transportError(c.scope.ctx, err)
	}
	return len(data), nil
}

// Close immediately disconnects and unblocks pending I/O without waiting for a
// remote close handshake. It is idempotent and does not stop the process.
func (c *PTYConnection) Close() error {
	c.stop()
	c.scope.close()
	c.closeOnce.Do(c.closeSocket)
	return c.closeErr
}

func (c *PTYConnection) closeSocket() {
	if err := c.socket.CloseNow(); err != nil && !errors.Is(err, net.ErrClosed) {
		c.closeErr = transportError(c.scope.ctx, err)
	}
}

// Resize changes the terminal's dimensions using the supplied request context.
func (c *PTYConnection) Resize(ctx context.Context, size TerminalSize) error {
	return c.handle.Resize(ctx, size)
}

// Handle returns the process handle for metadata, signals and deletion.
func (c *PTYConnection) Handle() *ProcessHandle { return c.handle }
