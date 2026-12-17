// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "strings"

// richFrameJoiner rejoins the interpreter's rich payloads that the sandbox
// splits across log frames (as the Python and TypeScript SDKs do). The sandbox
// writes each display, execute_result and error payload as one JSON object,
// and splits one larger than a log frame into consecutive frames of the same
// channel; read frame by frame, such a payload is never valid JSON. A payload
// is complete once its outermost object closes (brackets inside JSON strings
// do not count). A frame that does not start an object while nothing on its
// channel is pending (a whole non-object value, or the tail of a payload whose
// head the log no longer holds) passes through on its own. The consumer
// decodes every payload; one that is not valid JSON was cut short or is
// unreadable.
type richFrameJoiner struct {
	pending map[LogChannel]*richPending
	order   []LogChannel
}

type richPayload struct {
	channel LogChannel
	data    string
}

type richPending struct {
	parts    strings.Builder
	depth    int
	inString bool
	escape   bool
}

// feed scans data and reports whether the outermost value has closed.
func (p *richPending) feed(data string) bool {
	p.parts.WriteString(data)
	for index := range len(data) {
		character := data[index]
		switch {
		case p.inString && p.escape:
			p.escape = false
		case p.inString && character == '\\':
			p.escape = true
		case p.inString:
			p.inString = character != '"'
		case character == '"':
			p.inString = true
		case character == '{' || character == '[':
			p.depth++
		case character == '}' || character == ']':
			p.depth--
			if p.depth <= 0 {
				return true
			}
		}
	}
	return false
}

// push adds one frame of a rich channel and returns the payload it completes.
func (j *richFrameJoiner) push(channel LogChannel, data string) (richPayload, bool) {
	pending, ok := j.pending[channel]
	if !ok {
		if data == "" {
			return richPayload{}, false
		}
		if !strings.HasPrefix(strings.TrimLeft(data, " \t\r\n"), "{") {
			return richPayload{channel: channel, data: data}, true
		}
		if j.pending == nil {
			j.pending = make(map[LogChannel]*richPending)
		}
		pending = &richPending{}
		j.pending[channel] = pending
		j.order = append(j.order, channel)
	}
	if !pending.feed(data) {
		return richPayload{}, false
	}
	j.drop(channel)
	return richPayload{channel: channel, data: pending.parts.String()}, true
}

func (j *richFrameJoiner) drop(channel LogChannel) {
	delete(j.pending, channel)
	for index, pending := range j.order {
		if pending == channel {
			j.order = append(j.order[:index], j.order[index+1:]...)
			break
		}
	}
}

// flush returns the payloads still incomplete (the log ended, or lost frames).
func (j *richFrameJoiner) flush() []richPayload {
	flushed := make([]richPayload, 0, len(j.order))
	for _, channel := range j.order {
		flushed = append(flushed, richPayload{channel: channel, data: j.pending[channel].parts.String()})
	}
	j.pending, j.order = nil, nil
	return flushed
}

// droppedPayloadWarning is the logged message for a rich payload that is not
// valid JSON; the channel, the payload's size in bytes and the process are its
// attributes (the Python and TypeScript SDKs put them in the warning text).
const droppedPayloadWarning = "interpreter output dropped: a payload is not valid JSON (cut short or unreadable)"

// The attribute keys of droppedPayloadWarning.
const (
	droppedPayloadChannelKey = "channel"
	droppedPayloadBytesKey   = "bytes"
	droppedPayloadProcessKey = "processId"
)
