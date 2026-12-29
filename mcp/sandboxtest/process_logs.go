// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

type logOptions struct {
	cursor        string
	start         int
	limit         int
	encoding      string
	urlSafeBase64 bool
}

func (d *Daemon) processLogs(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if query.Get("follow") == "true" && r.Header.Get("Last-Event-ID") != "" {
		query.Set("cursor", r.Header.Get("Last-Event-ID"))
	}
	options, err := parseLogOptions(query)
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	if query.Get("follow") == "true" {
		d.followLogs(w, r, options)
		return
	}
	snapshot, err := d.readLogs(r.PathValue("id"), options)
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	d.afterLogPage(r.PathValue("id"))
	d.write(w, r, response{status: 200, media: "application/json", body: encode(d, snapshot.page)})
}

func parseLogOptions(query url.Values) (logOptions, *failure) {
	options := logOptions{cursor: query.Get("cursor"), encoding: query.Get("encoding"), limit: 1000}
	if options.encoding == "" {
		options.encoding = "text"
	}
	bad := &failure{Status: 400, Code: "BAD_REQUEST", Message: "invalid log encoding or limit"}
	if options.encoding != "text" && options.encoding != "base64" {
		return logOptions{}, bad
	}
	if query.Has("limit") {
		limit, err := strconv.ParseUint(query.Get("limit"), 10, 64)
		if err != nil {
			return logOptions{}, bad
		}
		if limit > 5000 {
			options.limit = 5000
		} else {
			options.limit = int(limit)
		}
	}
	return options, nil
}

type logSnapshot struct {
	page    logPage
	process processDTO
	changed <-chan struct{}
}

func (d *Daemon) readLogs(id string, options logOptions) (logSnapshot, *failure) {
	now := d.currentTime()
	d.mu.Lock()
	defer d.mu.Unlock()
	entry := d.lookupProcess(id, now)
	if entry == nil {
		return logSnapshot{}, processMissing()
	}
	start, err := entry.cursorIndex(options.cursor)
	if err != nil {
		return logSnapshot{}, err
	}
	if start < entry.retainedFrom {
		return logSnapshot{}, &failure{
			Status: 409, Code: "CURSOR_EXPIRED", Message: "the requested position was evicted by log retention",
			FirstAvailableCursor: entry.logs[entry.retainedFrom-1].cursor,
		}
	}
	selection := options
	// Answer the position in its own encoding, as the daemon does, never as
	// the request spelled it: the decoder accepts line breaks, which would
	// otherwise reach an event stream's id field.
	selection.cursor = base64.RawURLEncoding.EncodeToString([]byte(entry.record.ID + ":" + strconv.Itoa(start)))
	selection.start = start
	selection.urlSafeBase64 = d.urlSafeLogBase64
	return logSnapshot{
		page: entry.logPage(selection), process: entry.snapshot(), changed: entry.changed,
	}, nil
}

func (p *processEntry) cursorIndex(cursor string) (int, *failure) {
	if cursor == "" {
		return 0, nil
	}
	bad := &failure{Status: 400, Code: "INVALID_CURSOR", Message: "invalid process log cursor"}
	if len(cursor) > 1024 {
		return 0, bad
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, bad
	}
	raw, found := strings.CutPrefix(string(decoded), p.record.ID+":")
	if !found {
		return 0, bad
	}
	index, err := strconv.Atoi(raw)
	if err != nil || index < 0 || index > len(p.logs) {
		return 0, bad
	}
	return index, nil
}

func (p *processEntry) logPage(options logOptions) logPage {
	start := max(options.start, p.retainedFrom)
	end := min(len(p.logs), start+options.limit)
	page := logPage{
		Frames: make([]encodedFrame, 0, end-start), NextCursor: options.cursor,
		EOF: p.record.State == "terminal" && end == len(p.logs),
	}
	if p.retainedFrom > 0 {
		page.TruncatedHead = true
		page.FirstAvailableCursor = p.logs[p.retainedFrom-1].cursor
	}
	pending := make(map[string][]byte)
	for index, frame := range p.logs[start:end] {
		var data string
		if options.encoding == "base64" {
			encoding := base64.StdEncoding
			if options.urlSafeBase64 {
				encoding = base64.RawURLEncoding
			}
			data = encoding.EncodeToString(frame.Data)
		} else {
			if _, primed := pending[frame.Channel]; !primed {
				pending[frame.Channel] = p.precedingText(start + index)
			}
			var rest []byte
			data, rest = decodeFrameText(append(pending[frame.Channel], frame.Data...))
			pending[frame.Channel] = rest
		}
		page.Frames = append(page.Frames, encodedFrame{
			Cursor: frame.cursor, Channel: frame.Channel, Timestamp: frame.Timestamp.UnixMilli(), Data: data,
		})
		page.NextCursor = frame.cursor
	}
	return page
}

// At most three bytes of the same channel can precede an incomplete UTF-8 rune.
// Links skip unrelated channels and empty frames without replaying earlier data.
func (p *processEntry) precedingText(index int) []byte {
	var prefix []byte
	for previous := p.logs[index].previous; previous > p.retainedFrom && len(prefix) < utf8.UTFMax-1; {
		frame := p.logs[previous-1]
		count := min(len(frame.Data), utf8.UTFMax-1-len(prefix))
		tail := frame.Data[len(frame.Data)-count:]
		prefix = append(append([]byte(nil), tail...), prefix...)
		previous = frame.previous
	}
	_, pending := decodeFrameText(prefix)
	return pending
}

func decodeFrameText(data []byte) (string, []byte) {
	var text strings.Builder
	offset := 0
	for offset < len(data) && utf8.FullRune(data[offset:]) {
		r, size := utf8.DecodeRune(data[offset:])
		text.WriteRune(r)
		offset += size
	}
	return text.String(), data[offset:]
}
