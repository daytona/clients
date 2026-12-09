// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"errors"
	"unicode/utf8"
)

var errOutputStop = errors.New("process output read completed")

type processOutput struct {
	cursor        logCursor
	window        outputWindow
	page          logPage
	pageReady     bool
	readBytes     int
	parsedBytes   int64 // JSON parsed from the daemon, bounded by logParseLimit
	truncatedHead bool
	stopped       bool
	rangeComplete bool
	sequence      int
	replay        *outputReplay
}

func newProcessOutput(rawCursor string) (*processOutput, error) {
	cursor, err := decodeLogCursor(rawCursor)
	if err != nil {
		return nil, err
	}
	window := outputWindow{headLimit: logHalf, tailLimit: logHalf}
	if cursor.Mode == "omitted" {
		window.headLimit, window.tailLimit = 2*logHalf, 0
	}
	return &processOutput{cursor: cursor, window: window}, nil
}

func (o *processOutput) resumeExpired(cursor string) error {
	if cursor == "" || len(cursor) > 1024 || cursor == o.cursor.Position.After {
		return &localError{"INVALID_RESPONSE", "the daemon did not provide a new retention cursor"}
	}
	o.cursor.Position = logPosition{After: cursor}
	o.cursor.Held = [logChannels][]byte{}
	o.cursor.Continued = [logChannels]bool{}
	o.truncatedHead = true
	return nil
}

func (o *processOutput) consume(frame logFrame) error {
	beforeFrame := o.cursor.Position.After
	offset := o.cursor.Position.Offset
	if offset > len(frame.data) {
		return &localError{"BAD_REQUEST", "cursor offset exceeds the log frame"}
	}
	end := len(frame.data)
	if o.cursor.End != nil && o.cursor.End.After == beforeFrame {
		end = o.cursor.End.Offset
		if end < offset || end > len(frame.data) {
			return invalidLogCursor()
		}
	}
	end = min(end, offset+o.readLimit()-o.readBytes)
	data := frame.data[offset:end]
	o.readBytes += len(data)
	if err := o.decode(data, frame.channel); err != nil {
		return err
	}
	if o.cursor.End != nil && o.cursor.End.After == beforeFrame && end == o.cursor.End.Offset {
		o.rangeComplete = true
		return errOutputStop
	}
	if end != len(frame.data) {
		return errOutputStop
	}
	o.cursor.Position = logPosition{After: frame.cursor}
	if o.cursor.End != nil && *o.cursor.End == o.cursor.Position {
		o.rangeComplete = true
		return errOutputStop
	}
	if o.readBytes >= o.readLimit() {
		return errOutputStop
	}
	return nil
}

func (o *processOutput) decode(data []byte, channel logChannel) error {
	held := o.cursor.Held[channel]
	raw := data
	if len(held) > 0 {
		raw = append(bytes.Clone(held), data...)
	}
	for len(raw) > 0 {
		if o.replay != nil && o.replay.observe(o.cursor, o.sequence) {
			return errOutputStop
		}
		if !utf8.FullRune(raw) {
			consumed := len(raw) - len(o.cursor.Held[channel])
			o.cursor.Position.Offset += consumed
			o.sequence += consumed
			o.cursor.Held[channel] = bytes.Clone(raw)
			return nil
		}
		_, size := utf8.DecodeRune(raw)
		if o.replay == nil && !o.window.append(outputAtom{raw[:size], channel, o.cursor, o.sequence}) {
			return errOutputStop
		}
		carried := len(o.cursor.Held[channel])
		o.cursor.Position.Offset += max(0, size-carried)
		o.sequence += max(0, size-carried)
		if carried > size {
			o.cursor.Held[channel] = bytes.Clone(o.cursor.Held[channel][size:])
		} else {
			o.cursor.Held[channel] = nil
		}
		o.cursor.Continued[channel] = raw[0] != '\n'
		raw = raw[size:]
	}
	return nil
}

func (o *processOutput) flushTerminal() {
	for channel := range logChannels {
		for len(o.cursor.Held[channel]) > 0 {
			raw := o.cursor.Held[channel]
			if !o.window.append(outputAtom{raw[:1], channel, o.cursor, o.sequence}) {
				o.stopped = true
				return
			}
			o.cursor.Held[channel] = bytes.Clone(raw[1:])
			o.cursor.Continued[channel] = true
		}
	}
}

func (o *processOutput) readLimit() int {
	if o.window.checkpoint != nil {
		// Reserve replay from the compact tail's checkpoint inside the same
		// eight-MiB raw-byte budget, rather than doubling the call's read bound.
		return (logReadLimit + o.window.checkpoint.sequence) / 2
	}
	return logReadLimit
}
