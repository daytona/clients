// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"fmt"
	"io"
	"net/http"
)

type streamState struct {
	processDTO
	Cursor string `json:"cursor"`
}

type streamEnd struct {
	Cursor string `json:"cursor"`
}

type streamError struct {
	Cursor               string `json:"cursor"`
	Message              string `json:"message"`
	FirstAvailableCursor string `json:"firstAvailableCursor,omitempty"`
}

func (d *Daemon) followLogs(w http.ResponseWriter, r *http.Request, initial logOptions) {
	options := initial
	// The daemon's follow loop chooses its own positive replay page size.
	if options.limit == 0 {
		options.limit = 500
	}
	snapshot, err := d.readLogs(r.PathValue("id"), options)
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	d.afterLogPage(r.PathValue("id"))
	if !d.openStream(w, r) {
		return
	}
	for {
		if !d.writeSnapshot(w, snapshot) {
			return
		}
		options.cursor = snapshot.page.NextCursor
		if snapshot.page.EOF {
			writeEvent(w, "eof", options.cursor, encode(d, streamEnd{Cursor: options.cursor}))
			return
		}
		if len(snapshot.page.Frames) < max(1, options.limit) {
			select {
			case <-r.Context().Done():
				return
			case <-snapshot.changed:
			}
		}
		var gone bool
		if snapshot, err, gone = d.readRetained(w, r, &options); gone {
			return
		}
		switch {
		case r.Context().Err() != nil:
			return
		case err != nil:
			writeEvent(w, "error", options.cursor, encode(d, streamError{Cursor: options.cursor, Message: err.Message}))
			return
		}
		d.afterLogPage(r.PathValue("id"))
	}
}

// readRetained reads the next page, moving past output that log retention
// evicted with a warning event for each move, as the daemon does. gone means
// the client went away while a warning was sent.
func (d *Daemon) readRetained(
	w http.ResponseWriter, r *http.Request, options *logOptions,
) (logSnapshot, *failure, bool) {
	snapshot, err := d.readLogs(r.PathValue("id"), *options)
	for err != nil && err.Code == "CURSOR_EXPIRED" && r.Context().Err() == nil {
		warning := streamError{
			Cursor: options.cursor, Message: err.Message, FirstAvailableCursor: err.FirstAvailableCursor,
		}
		if !writeEvent(w, "warning", err.FirstAvailableCursor, encode(d, warning)) {
			return snapshot, err, true
		}
		options.cursor = err.FirstAvailableCursor
		snapshot, err = d.readLogs(r.PathValue("id"), *options)
	}
	return snapshot, err, false
}

// openStream sends the stream's headers at once: a running process may have no
// output yet, and the client must see the stream open, and be able to cancel
// it, meanwhile. false means the client is gone.
func (d *Daemon) openStream(w http.ResponseWriter, r *http.Request) bool {
	d.write(w, r, response{status: 200, media: "text/event-stream"})
	return http.NewResponseController(w).Flush() == nil
}

// writeSnapshot sends frames before the final terminal state; false means
// the client is gone.
func (d *Daemon) writeSnapshot(w http.ResponseWriter, snapshot logSnapshot) bool {
	for _, frame := range snapshot.page.Frames {
		if !writeEvent(w, "log", frame.Cursor, encode(d, frame)) {
			return false
		}
	}
	if snapshot.page.EOF {
		return writeEvent(w, "state", snapshot.page.NextCursor, encode(d, streamState{
			processDTO: snapshot.process, Cursor: snapshot.page.NextCursor,
		}))
	}
	return true
}

// writeEvent sends one event with the cursor to resume after as its ID, as the
// daemon does, so a client's Last-Event-ID resumes a dropped stream. The stream
// is text/event-stream; the constant field prefix keeps it from being sniffed
// as HTML.
func writeEvent(w http.ResponseWriter, event, id string, data []byte) bool {
	if _, err := fmt.Fprintf(w, "event: %s\nid: %s\ndata: ", event, id); err != nil {
		return false
	}
	if _, err := w.Write(data); err != nil {
		return false
	}
	if _, err := io.WriteString(w, "\n\n"); err != nil {
		return false
	}
	return http.NewResponseController(w).Flush() == nil
}
