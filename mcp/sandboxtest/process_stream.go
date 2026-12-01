// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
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
	snapshot, err := d.readLogs(r.PathValue("id"), options)
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	d.write(w, r, response{status: 200, media: "text/event-stream"})
	for {
		state := streamState{processDTO: snapshot.process, Cursor: snapshot.cursor}
		if !writeEvent(w, "state", encode(d, state)) {
			return
		}
		for _, frame := range snapshot.page.Frames {
			if !writeEvent(w, "log", encode(d, frame)) {
				return
			}
		}
		options.cursor = snapshot.page.NextCursor
		if snapshot.page.EOF {
			writeEvent(w, "eof", encode(d, streamEnd{Cursor: options.cursor}))
			return
		}
		if len(snapshot.page.Frames) < options.limit {
			select {
			case <-r.Context().Done():
				return
			case <-snapshot.changed:
			}
		}
		snapshot, err = d.readLogs(r.PathValue("id"), options)
		for err != nil && err.Code == "CURSOR_EXPIRED" {
			warning := streamError{
				Cursor: options.cursor, Message: err.Message, FirstAvailableCursor: err.FirstAvailableCursor,
			}
			if !writeEvent(w, "warning", encode(d, warning)) {
				return
			}
			options.cursor = err.FirstAvailableCursor
			snapshot, err = d.readLogs(r.PathValue("id"), options)
		}
		if err != nil {
			writeEvent(w, "error", encode(d, streamError{Cursor: options.cursor, Message: err.Message}))
			return
		}
	}
}

func writeEvent(w http.ResponseWriter, event string, data []byte) bool {
	if _, err := io.WriteString(w, "event: "+event+"\ndata: "); err != nil {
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
