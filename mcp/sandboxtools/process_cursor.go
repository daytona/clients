// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"encoding/base64"
	"unicode/utf8"
)

const (
	logPageLimit = 12 << 20
	logReadLimit = 8 << 20
	// logParseLimit bounds the JSON one call parses from the daemon (log
	// pages, process records and retention answers), so output in tiny frames
	// cannot cost the server tens of seconds of parsing per call. Output in
	// ordinary frames reaches logReadLimit well within it. The forward read
	// stops logReplayReserve short of it, which only the tail replay uses, so
	// output in tiny frames still ends with its last 16 KiB.
	logParseLimit    = 32 << 20
	logReplayReserve = 4 << 20
	// logRecoveries bounds the retention answers one page read follows: a
	// daemon's floor moves a few times while a fast writer outruns the read.
	logRecoveries = 8
	// logPageFloor is the least budget a page request is sent with.
	logPageFloor = 64 << 10
	logHalf      = 16 << 10
	cursorLimit  = 8192
)

type logChannel uint8

const (
	logStdout logChannel = iota
	logStderr
	logPTY
	logResult
	logSetup
	logError
	logDisplay
	logChannels
)

func parseLogChannel(value string) (logChannel, error) {
	switch value {
	case "stdout":
		return logStdout, nil
	case "stderr":
		return logStderr, nil
	case "pty":
		return logPTY, nil
	case "execute_result":
		return logResult, nil
	case "setup":
		return logSetup, nil
	case "error":
		return logError, nil
	case "display":
		return logDisplay, nil
	default:
		return 0, &localError{"INVALID_RESPONSE", "unknown process log channel"}
	}
}

func (ch logChannel) prefix() string {
	switch ch {
	case logSetup:
		return "[setup] "
	case logError:
		return "[error] "
	case logDisplay:
		return "[display] "
	case logStdout, logStderr, logPTY, logResult, logChannels:
		return ""
	}
	return ""
}

func (ch logChannel) stream() int {
	switch ch {
	case logStdout, logPTY, logResult:
		return 0
	case logStderr, logSetup, logError, logDisplay, logChannels:
		return 1
	}
	return 1
}

type logPosition struct {
	After  string `json:"after"`
	Offset int    `json:"offset"`
}

// Positions count raw bytes, not decoded text or generated channel prefixes.
// Held and Continued preserve the seven independent channel decoders.
type logCursor struct {
	Version   int                 `json:"v"`
	Mode      string              `json:"mode"`
	Position  logPosition         `json:"position"`
	Held      [logChannels][]byte `json:"held"`
	Continued [logChannels]bool   `json:"continued"`
	End       *logPosition        `json:"end,omitempty"`
}

func decodeLogCursor(value string) (logCursor, error) {
	cursor := logCursor{Version: 1, Mode: "next"}
	if value == "" {
		return cursor, nil
	}
	if len(value) > cursorLimit {
		return cursor, invalidLogCursor()
	}
	cursor = logCursor{}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return cursor, invalidLogCursor()
	}
	scanner := newJSONScanner(bytes.NewReader(raw))
	if err = cursor.scan(scanner); err != nil || scanner.finish() != nil || !cursor.valid() {
		return cursor, invalidLogCursor()
	}
	return cursor, nil
}

func (c logCursor) valid() bool {
	if c.Version != 1 || !c.Position.valid() {
		return false
	}
	switch c.Mode {
	case "next":
		if c.End != nil {
			return false
		}
	case "omitted":
		if c.End == nil || !c.End.valid() {
			return false
		}
	default:
		return false
	}
	for _, held := range c.Held {
		if len(held) > 3 || (len(held) > 0 && utf8.FullRune(held)) {
			return false
		}
	}
	return true
}

func (p logPosition) valid() bool {
	return len(p.After) <= 1024 && utf8.ValidString(p.After) && p.Offset >= 0 && p.Offset <= 64<<10
}

func (c logCursor) encode() (string, error) {
	raw, err := compactJSON(c)
	if err != nil {
		return "", err
	}
	if base64.RawURLEncoding.EncodedLen(len(raw)) > cursorLimit {
		return "", &localError{"INVALID_RESPONSE", "daemon cursor exceeds the process-output cursor budget"}
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func invalidLogCursor() error {
	return &localError{"BAD_REQUEST", "cursor is not a process-output cursor returned by these tools"}
}
