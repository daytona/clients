// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"slices"
	"time"
)

// Process is a manual process fixture using the daemon's wire vocabulary.
// PutProcess fills omitted ID, kind, state, cwd, stdin, retention and timestamps.
// Nothing executes on the host: FinishProcess controls completion.
type Process struct {
	ID            string        `json:"id"`
	Kind          string        `json:"kind"`
	State         string        `json:"state"`
	Cwd           string        `json:"cwd"`
	Stdin         string        `json:"stdin"`
	KeepLogs      string        `json:"keepLogs"`
	Name          string        `json:"name,omitempty"`
	Argv          []string      `json:"argv,omitempty"`
	ShellCommand  string        `json:"shellCommand,omitempty"`
	Code          string        `json:"code,omitempty"`
	Language      string        `json:"language,omitempty"`
	SessionID     string        `json:"sessionId,omitempty"`
	Shell         string        `json:"shell,omitempty"`
	ResolvedShell string        `json:"resolvedShell,omitempty"`
	User          string        `json:"user,omitempty"`
	Tag           string        `json:"tag,omitempty"`
	Login         bool          `json:"login"`
	System        bool          `json:"system"`
	PID           *int32        `json:"pid,omitempty"`
	TimeoutMS     *int64        `json:"timeoutMs,omitempty"`
	Terminal      *TerminalSize `json:"terminal,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	StartedAt     time.Time     `json:"startedAt,omitzero"`
	ExitedAt      time.Time     `json:"exitedAt,omitzero"`
	Reason        string        `json:"reason,omitempty"`
	ExitCode      *int32        `json:"exitCode,omitempty"`
	Signal        string        `json:"signal,omitempty"`
}

// TerminalSize configures a PTY fixture's geometry.
type TerminalSize struct {
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// ExitResult is the daemon's terminal result. A nil ExitCode means unknown.
type ExitResult struct {
	Reason   string `json:"reason,omitempty"`
	ExitCode *int32 `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
}

// LogFrame holds exact bytes before response encoding. A zero Timestamp uses
// the fixture clock; an empty Channel uses stdout.
type LogFrame struct {
	Channel   string
	Data      []byte
	Timestamp time.Time
}

type processEntry struct {
	record        Process
	logs          []storedFrame
	logHeads      map[string]int
	changed       chan struct{}
	retainedFrom  int
	afterLogPages []func()
}

type storedFrame struct {
	LogFrame
	cursor   string
	previous int
}

type processDTO struct {
	Process
	TruncatedHead        bool     `json:"truncatedHead"`
	FirstAvailableCursor string   `json:"firstAvailableCursor,omitempty"`
	LastCursor           string   `json:"lastCursor,omitempty"`
	Logs                 *logPage `json:"logs,omitempty"`
}

type processList struct {
	Items []processDTO `json:"items"`
}

type encodedFrame struct {
	Cursor    string `json:"cursor"`
	Channel   string `json:"channel"`
	Timestamp int64  `json:"timestamp"`
	Data      string `json:"data"`
}

type logPage struct {
	Frames               []encodedFrame `json:"frames"`
	NextCursor           string         `json:"nextCursor"`
	TruncatedHead        bool           `json:"truncatedHead"`
	EOF                  bool           `json:"eof"`
	FirstAvailableCursor string         `json:"firstAvailableCursor,omitempty"`
}

func cloneProcess(p Process) Process {
	snapshot := p
	snapshot.Argv = slices.Clone(p.Argv)
	snapshot.PID = clonePointer(p.PID)
	snapshot.ExitCode = clonePointer(p.ExitCode)
	snapshot.TimeoutMS = clonePointer(p.TimeoutMS)
	snapshot.Terminal = clonePointer(p.Terminal)
	return snapshot
}

func clonePointer[T int32 | int64 | TerminalSize](value *T) *T {
	if value == nil {
		return nil
	}
	snapshot := *value
	return &snapshot
}

func (p *processEntry) snapshot() processDTO {
	snapshot := processDTO{Process: cloneProcess(p.record)}
	if p.retainedFrom > 0 {
		snapshot.TruncatedHead = true
		snapshot.FirstAvailableCursor = p.logs[p.retainedFrom-1].cursor
	}
	if len(p.logs) != 0 {
		snapshot.LastCursor = p.logs[len(p.logs)-1].cursor
	}
	return snapshot
}

func (p *processEntry) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}
