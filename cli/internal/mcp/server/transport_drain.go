// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"bytes"
	"encoding/json"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// openCalls counts the requests read from the input and not yet answered.
// The SDK stops answering once its input ends, so the end of the input is
// reported only after every request read before it has an answer: a client
// that writes its requests and closes its input, as a pipe does, still gets
// every answer. A signal, a closed transport or a failed write ends the wait.
type openCalls struct {
	mu sync.Mutex
	// open holds distinct IDs: the SDK refuses a request that reuses an ID
	// still in flight, answering it with a null ID, so the ID stays open until
	// the original request is answered, and only that answer closes it.
	open     map[jsonrpc.ID]struct{}
	line     []byte // the unterminated end of the input read so far
	skipping bool   // the current line exceeds the line limit; the SDK refuses it
	changed  chan struct{}
	stopped  bool
}

func newOpenCalls() *openCalls { return &openCalls{changed: make(chan struct{})} }

// read records the requests and cancellations in a chunk of the input.
func (c *openCalls) read(data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			c.buffer(data)
			return
		}
		c.buffer(data[:end])
		if !c.skipping {
			c.count(c.line)
		}
		c.line, c.skipping = c.line[:0], false
		data = data[end+1:]
	}
}

func (c *openCalls) buffer(data []byte) {
	if c.skipping || len(c.line)+len(data) > 4<<20 {
		c.line, c.skipping = c.line[:0], true
		return
	}
	c.line = append(c.line, data...)
}

// end records a final message that has no line break after it.
func (c *openCalls) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.skipping && len(bytes.TrimSpace(c.line)) > 0 {
		c.count(c.line)
	}
	c.line, c.skipping = nil, false
}

func (c *openCalls) count(line []byte) {
	type envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			RequestID json.RawMessage `json:"requestId"`
		} `json:"params"`
	}
	var envelopes []envelope
	if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 && trimmed[0] == '[' {
		if json.Unmarshal(trimmed, &envelopes) != nil {
			return // The SDK answers or refuses what it cannot decode.
		}
	} else {
		var item envelope
		if json.Unmarshal(trimmed, &item) != nil {
			return
		}
		envelopes = []envelope{item}
	}
	for _, item := range envelopes {
		switch {
		case item.Method == "notifications/cancelled" && len(item.Params.RequestID) > 0:
			// The SDK drops the answer to a cancelled request.
			if id, err := decodeID(item.Params.RequestID); err == nil {
				c.answer(id)
			}
		case item.Method != "" && len(item.ID) > 0:
			if id, err := decodeID(item.ID); err == nil && id.IsValid() {
				if c.open == nil {
					c.open = make(map[jsonrpc.ID]struct{})
				}
				c.open[id] = struct{}{}
			}
		}
	}
}

// answered records responses written to the output.
func (c *openCalls) answered(ids []jsonrpc.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		c.answer(id)
	}
}

func (c *openCalls) answer(id jsonrpc.ID) {
	if _, open := c.open[id]; !open {
		return
	}
	delete(c.open, id)
	if !c.stopped { // A stopped wait has already been released.
		close(c.changed)
		c.changed = make(chan struct{})
	}
}

// stop ends any wait: the transport closed or the output failed.
func (c *openCalls) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stopped {
		c.stopped = true
		close(c.changed)
	}
}

// wait returns once every request read has an answer, or the wait stops.
func (c *openCalls) wait() {
	for {
		c.mu.Lock()
		if len(c.open) == 0 || c.stopped {
			c.mu.Unlock()
			return
		}
		changed := c.changed
		c.mu.Unlock()
		<-changed
	}
}
