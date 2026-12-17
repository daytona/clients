// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// richFrameJoiner rejoins the interpreter's rich payloads that the sandbox
// splits across log frames (as the Python and TypeScript SDKs do). The sandbox
// writes each display, execute_result and error payload as one compact JSON
// object, and splits one larger than a log frame into consecutive frames of
// the same channel; read frame by frame, such a payload is never valid JSON. A
// frame that starts an object ({" or {}, JSON whitespace allowed) opens a
// payload, which is complete once its outermost object closes (brackets
// inside JSON strings do not count). Any other frame while nothing on its
// channel is open passes through on its own. The consumer decodes every
// payload; one that is not an output object was cut short or is unreadable.
//
// A log read from its start is in step with the payloads: its first frame on
// a channel starts one. After a gap (retention removed frames: gap), a channel
// is out of step until a payload completes on it: a surviving frame may be the
// tail of a payload whose head is gone, and a tail can begin at a nested
// object. Each frame that starts an object is then a candidate, and the oldest
// candidate that closes at the end of a frame as valid JSON puts the channel
// back in step; the frames before it are one dropped payload. At most
// richMaxCandidates candidates are kept per channel (a new one drops the
// oldest), so every frame is scanned a bounded number of times. A payload that
// closes before the end of its frame, or grows past richMaxPayloadBytes (twice
// the largest output the sandbox writes), is dropped too, and leaves its
// channel out of step; one that ends with its frame past that size is dropped
// and leaves its channel in step.
//
// Every payload the joiner returns says whether the joiner dropped it; the
// consumer decodes the others.
type richFrameJoiner struct {
	open      map[LogChannel]*richChannel
	order     []LogChannel
	outOfStep map[LogChannel]bool
	// maxPayload is richMaxPayloadBytes unless a test sets it.
	maxPayload int
}

// richMaxPayloadBytes is the largest payload kept open.
const richMaxPayloadBytes = 32 * 1024 * 1024

// richMaxCandidates is the most resynchronization candidates kept per channel.
const richMaxCandidates = 8

var richHead = regexp.MustCompile(`^[ \t\r\n]*\{[ \t\r\n]*(?:["}]|$)`)

var richChannels = []LogChannel{LogChannelDisplay, LogChannelExecuteResult, LogChannelError}

// richPayload is one payload of a rich channel; dropped when the joiner left
// it out (cut short, past richMaxPayloadBytes, or frames that cannot be one).
type richPayload struct {
	channel LogChannel
	data    string
	dropped bool
}

type richChannel struct {
	frames     []string
	candidates []*richCandidate
	size       int
}

// richCandidate is the scan of one possible payload, from the frame at start.
type richCandidate struct {
	start    int
	size     int
	depth    int
	inString bool
	escape   bool
}

// feed scans data and returns the index just past the close of the outermost
// value, or -1 while it is open.
func (c *richCandidate) feed(data string) int {
	c.size += len(data)
	for index := range len(data) {
		character := data[index]
		switch {
		case c.inString && c.escape:
			c.escape = false
		case c.inString && character == '\\':
			c.escape = true
		case c.inString:
			c.inString = character != '"'
		case character == '"':
			c.inString = true
		case character == '{' || character == '[':
			c.depth++
		case character == '}' || character == ']':
			c.depth--
			if c.depth <= 0 {
				return index + 1
			}
		}
	}
	return -1
}

// richEndsFrame reports whether a value closed at end ends the frame: a
// payload is never followed by anything else in its last frame.
func richEndsFrame(data string, end int) bool {
	return strings.TrimLeft(data[end:], " \t\r\n") == ""
}

func (j *richFrameJoiner) limit() int {
	if j.maxPayload > 0 {
		return j.maxPayload
	}
	return richMaxPayloadBytes
}

// push adds one frame of a rich channel and returns the payloads it completes
// or drops.
func (j *richFrameJoiner) push(channel LogChannel, data string) []richPayload {
	if data == "" {
		return nil
	}
	state, ok := j.open[channel]
	outOfStep := j.outOfStep[channel]
	head := richHead.MatchString(data)
	if !ok {
		if !head && !outOfStep {
			return []richPayload{{channel: channel, data: data}}
		}
		if j.open == nil {
			j.open = make(map[LogChannel]*richChannel)
		}
		state = &richChannel{}
		j.open[channel] = state
		j.order = append(j.order, channel)
	}
	state.frames = append(state.frames, data)
	state.size += len(data)
	if head && (outOfStep || len(state.candidates) == 0) {
		state.candidates = append(state.candidates, &richCandidate{start: len(state.frames) - 1})
		if len(state.candidates) > richMaxCandidates {
			state.candidates = slices.Delete(state.candidates, 0, 1)
		}
	}
	closes := make([]int, len(state.candidates))
	for index, candidate := range state.candidates {
		closes[index] = candidate.feed(data)
	}
	if !outOfStep {
		end := -1
		if len(closes) > 0 {
			end = closes[0]
		}
		return j.inStep(channel, state, data, end)
	}
	return j.resync(channel, state, data, closes)
}

func (j *richFrameJoiner) inStep(channel LogChannel, state *richChannel, data string, end int) []richPayload {
	if end < 0 && state.size <= j.limit() {
		return nil
	}
	j.drop(channel)
	endsFrame := end >= 0 && richEndsFrame(data, end)
	if !endsFrame {
		// Grown past any real payload, or closed before the frame ends: the
		// frames that follow may be the rest of something else.
		j.setOutOfStep(channel, true)
	}
	dropped := !endsFrame || state.size > j.limit()
	return []richPayload{{channel: channel, data: strings.Join(state.frames, ""), dropped: dropped}}
}

func (j *richFrameJoiner) resync(channel LogChannel, state *richChannel, data string, closes []int) []richPayload {
	var payloads []richPayload
	remaining := state.candidates[:0:0]
	for index, candidate := range state.candidates {
		end := closes[index]
		if end < 0 {
			remaining = append(remaining, candidate)
			continue
		}
		if !richEndsFrame(data, end) {
			continue
		}
		payload := strings.Join(state.frames[candidate.start:], "")
		if !utf8.ValidString(payload) || !json.Valid([]byte(payload)) {
			continue
		}
		j.drop(channel)
		j.setOutOfStep(channel, false)
		if candidate.start > 0 {
			dropped := strings.Join(state.frames[:candidate.start], "")
			payloads = append(payloads, richPayload{channel: channel, data: dropped, dropped: true})
		}
		return append(payloads, richPayload{channel: channel, data: payload, dropped: candidate.size > j.limit()})
	}
	limit := j.limit()
	state.candidates = slices.DeleteFunc(remaining, func(candidate *richCandidate) bool {
		return candidate.size > limit
	})
	if len(state.candidates) > 0 {
		if shift := state.candidates[0].start; shift > 0 {
			dropped := strings.Join(state.frames[:shift], "")
			payloads = append(payloads, richPayload{channel: channel, data: dropped, dropped: true})
			state.frames = slices.Clone(state.frames[shift:])
			state.size = state.candidates[0].size
			for _, candidate := range state.candidates {
				candidate.start -= shift
			}
		}
	} else if state.size > limit {
		j.drop(channel)
		payloads = append(payloads, richPayload{channel: channel, data: strings.Join(state.frames, ""), dropped: true})
	}
	return payloads
}

func (j *richFrameJoiner) setOutOfStep(channel LogChannel, outOfStep bool) {
	if !outOfStep {
		delete(j.outOfStep, channel)
		return
	}
	if j.outOfStep == nil {
		j.outOfStep = make(map[LogChannel]bool)
	}
	j.outOfStep[channel] = true
}

func (j *richFrameJoiner) drop(channel LogChannel) {
	delete(j.open, channel)
	j.order = slices.DeleteFunc(j.order, func(open LogChannel) bool { return open == channel })
}

// gap records that retention removed frames before the next one: the payloads
// still open cannot complete (returned, dropped), and every channel is out of
// step until a payload completes on it.
func (j *richFrameJoiner) gap() []richPayload {
	dropped := j.flush()
	for _, channel := range richChannels {
		j.setOutOfStep(channel, true)
	}
	return dropped
}

// flush returns the payloads still incomplete (the log ended, or lost frames),
// all dropped.
func (j *richFrameJoiner) flush() []richPayload {
	flushed := make([]richPayload, 0, len(j.order))
	for _, channel := range j.order {
		data := strings.Join(j.open[channel].frames, "")
		flushed = append(flushed, richPayload{channel: channel, data: data, dropped: true})
	}
	j.open, j.order = nil, nil
	return flushed
}

// droppedPayloadWarning is the logged message for a rich payload that yields
// no output or error; the channel, the payload's size in bytes and the process
// are its attributes (the Python and TypeScript SDKs put them in the warning
// text).
const droppedPayloadWarning = "interpreter output dropped: " +
	"a payload was cut short, larger than 32 MiB, or not an output object"

// The attribute keys of droppedPayloadWarning.
const (
	droppedPayloadChannelKey = "channel"
	droppedPayloadBytesKey   = "bytes"
	droppedPayloadProcessKey = "processId"
)
