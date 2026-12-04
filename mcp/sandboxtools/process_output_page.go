// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

type logFrame struct {
	cursor  string
	channel logChannel
	data    []byte
}

type logPage struct {
	frames    int
	limit     int
	eof       bool
	next      string
	bodyLimit bool
}

func (o *processOutput) scanPage(s *jsonScanner) error {
	o.page = logPage{limit: 1000}
	o.pageReady = true
	var framesSeen, nextSeen, eofSeen, truncatedSeen bool
	var declaredNext string
	err := s.object(func(key string) error {
		switch key {
		case "frames":
			if framesSeen {
				return errJSONSyntax
			}
			framesSeen = true
			return s.array(func() error { return o.scanFrame(s) })
		case "nextCursor":
			if nextSeen {
				return errJSONSyntax
			}
			nextSeen = true
			return scanLogValue(s, &declaredNext)
		case "eof":
			if eofSeen {
				return errJSONSyntax
			}
			eofSeen = true
			return scanLogValue(s, &o.page.eof)
		case "truncatedHead":
			if truncatedSeen {
				return errJSONSyntax
			}
			truncatedSeen = true
			var truncated bool
			if scanErr := scanLogValue(s, &truncated); scanErr != nil {
				return scanErr
			}
			o.truncatedHead = o.truncatedHead || truncated
			return nil
		default:
			_, scanErr := s.value(1024)
			return scanErr
		}
	})
	if err != nil {
		o.stopAtLimit(err)
		return err
	}
	return o.finishPage([4]bool{framesSeen, nextSeen, eofSeen, truncatedSeen}, declaredNext)
}

func (o *processOutput) finishPage(seen [4]bool, declaredNext string) error {
	if seen != [4]bool{true, true, true, true} {
		return &localError{"INVALID_RESPONSE", "incomplete process log page"}
	}
	if o.page.frames > 0 && declaredNext != o.cursor.Position.After {
		return &localError{"INVALID_RESPONSE", "process log page cursor does not match its final frame"}
	}
	o.page.next = declaredNext
	if o.page.frames == 0 {
		if o.cursor.Position.Offset != 0 {
			return invalidLogCursor()
		}
		if o.cursor.Position.After != "" && o.page.next != o.cursor.Position.After {
			return &localError{"INVALID_RESPONSE", "empty process log page changed its cursor"}
		}
		o.cursor.Position = logPosition{After: o.page.next}
	}
	return nil
}

func (o *processOutput) scanFrame(s *jsonScanner) error {
	frame, err := scanLogFrame(s)
	if err != nil {
		return err
	}
	o.page.frames++
	if err = o.consume(frame); err != nil {
		o.page.next = o.cursor.Position.After
		return err
	}
	o.page.next = frame.cursor
	return nil
}

func (o *processOutput) stopAtLimit(err error) {
	if errors.Is(err, ErrBodyLimit) || errors.Is(err, errOutputStop) {
		o.page.bodyLimit = errors.Is(err, ErrBodyLimit)
		o.stopped = true
	}
}

func scanLogFrame(s *jsonScanner) (logFrame, error) {
	var wire struct {
		cursor, channel, data string
	}
	var seen [4]bool
	err := s.object(func(key string) error {
		switch key {
		case "data":
			if seen[0] {
				return errJSONSyntax
			}
			seen[0] = true
			return scanLogValueLimit(s, &wire.data, 96<<10)
		case "cursor":
			if seen[1] {
				return errJSONSyntax
			}
			seen[1] = true
			return scanLogValue(s, &wire.cursor)
		case "channel":
			if seen[2] {
				return errJSONSyntax
			}
			seen[2] = true
			return scanLogValue(s, &wire.channel)
		case "timestamp":
			if seen[3] {
				return errJSONSyntax
			}
			seen[3] = true
			var timestamp int64
			return scanLogValue(s, &timestamp)
		default:
			_, scanErr := s.value(1024)
			return scanErr
		}
	})
	if err != nil {
		return logFrame{}, err
	}
	if seen != [4]bool{true, true, true, true} || wire.cursor == "" {
		return logFrame{}, &localError{"INVALID_RESPONSE", "incomplete process log frame"}
	}
	channel, err := parseLogChannel(wire.channel)
	if err != nil {
		return logFrame{}, err
	}
	data, err := decodeLogData(wire.data)
	if err != nil {
		return logFrame{}, err
	}
	if len(data) > 64<<10 {
		return logFrame{}, &localError{"INVALID_RESPONSE", "process log frame exceeds 64 KiB"}
	}
	return logFrame{cursor: wire.cursor, channel: channel, data: data}, nil
}

// The supported daemon floor used URL-safe unpadded base64; current daemons
// use the standard padded alphabet.
func decodeLogData(value string) ([]byte, error) {
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding.Strict(), base64.RawStdEncoding.Strict(),
		base64.URLEncoding.Strict(), base64.RawURLEncoding.Strict(),
	} {
		data, err := encoding.DecodeString(value)
		if err == nil {
			return data, nil
		}
	}
	return nil, &localError{"INVALID_RESPONSE", "invalid base64 in a process log frame"}
}

// The destination is one scalar wire field, never a domain value.
func scanLogValue(s *jsonScanner, destination any) error {
	return scanLogValueLimit(s, destination, 1024)
}

func scanLogValueLimit(s *jsonScanner, destination any, limit int) error {
	raw, err := s.value(limit)
	if err != nil {
		return err
	}
	if string(raw) == "null" {
		return errJSONSyntax
	}
	if err = json.Unmarshal(raw, destination); err != nil {
		return fmt.Errorf("decode log member: %w", err)
	}
	return nil
}
