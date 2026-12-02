// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"time"
)

// SetClock replaces the process timestamp/retention clock. The callback runs
// outside the daemon lock and must be concurrency-safe. Nil restores time.Now.
func (d *Daemon) SetClock(clock func() time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.clock = clock
	if clock == nil {
		d.clock = time.Now
	}
}

func (d *Daemon) currentTime() time.Time {
	d.mu.RLock()
	clock := d.clock
	d.mu.RUnlock()
	return clock().UTC()
}

// PutProcess seeds or replaces a process, preserving existing logs for the same
// ID. It returns the stable ID, generating one when omitted.
func (d *Daemon) PutProcess(process Process) string {
	d.t.Helper()
	now := d.currentTime()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.putProcess(process, now).record.ID
}

func (d *Daemon) putProcess(process Process, now time.Time) *processEntry {
	p := cloneProcess(process)
	for p.ID == "" {
		d.nextProcess++
		candidate := "process-" + strconv.FormatUint(d.nextProcess, 10)
		if d.processes[candidate] == nil {
			p.ID = candidate
		}
	}
	if p.Kind == "" {
		p.Kind = "exec"
	}
	if p.State == "" {
		p.State = "running"
	}
	if p.Cwd == "" {
		p.Cwd = d.info.WorkDir
	}
	if p.Stdin == "" {
		p.Stdin = "closed"
	}
	if p.KeepLogs == "" {
		p.KeepLogs = "on_exit_ttl"
		if p.Name != "" {
			p.KeepLogs = "until_cleanup"
		}
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	d.fillLifecycle(&p, now)
	entry := d.processes[p.ID]
	if entry == nil {
		entry = &processEntry{changed: make(chan struct{})}
		d.processes[p.ID] = entry
	} else {
		entry.notify()
	}
	entry.record = p
	return entry
}

func (d *Daemon) fillLifecycle(p *Process, now time.Time) {
	switch p.State {
	case "running":
		if p.StartedAt.IsZero() {
			p.StartedAt = now
		}
		if p.PID == nil && p.Kind != "code" && p.SessionID == "" {
			d.nextPID++
			pid := d.nextPID
			p.PID = &pid
		}
	case "terminal":
		p.PID = nil
		if p.ExitedAt.IsZero() {
			p.ExitedAt = now
		}
		if p.Reason == "" {
			p.Reason = "exited"
		}
	}
}

// Process returns an independent snapshot by stable ID or live name.
func (d *Daemon) Process(id string) (Process, bool) {
	now := d.currentTime()
	d.mu.Lock()
	defer d.mu.Unlock()
	entry := d.lookupProcess(id, now)
	if entry == nil {
		return Process{}, false
	}
	return cloneProcess(entry.record), true
}

// FinishProcess completes a fixture and releases all pending waits.
func (d *Daemon) FinishProcess(id string, result ExitResult) {
	d.t.Helper()
	now := d.currentTime()
	d.mu.Lock()
	defer d.mu.Unlock()
	entry := d.lookupProcess(id, now)
	if entry == nil {
		d.t.Errorf("FinishProcess: unknown process %q", id)
		return
	}
	finishProcess(entry, result, now)
}

func finishProcess(entry *processEntry, result ExitResult, now time.Time) {
	entry.record.State, entry.record.ExitedAt, entry.record.PID = "terminal", now, nil
	entry.record.Reason, entry.record.Signal = result.Reason, result.Signal
	entry.record.ExitCode = clonePointer(result.ExitCode)
	if result.Reason == "" {
		entry.record.Reason = "exited"
	}
	entry.notify()
}

// AppendLog appends owned bytes and returns that frame's opaque cursor.
func (d *Daemon) AppendLog(id string, frame LogFrame) string {
	d.t.Helper()
	now := d.currentTime()
	d.mu.Lock()
	defer d.mu.Unlock()
	entry := d.lookupProcess(id, now)
	if entry == nil {
		d.t.Errorf("AppendLog: unknown process %q", id)
		return ""
	}
	if entry.record.KeepLogs == "none" {
		return ""
	}
	snapshot := frame
	snapshot.Data = bytes.Clone(frame.Data)
	if snapshot.Timestamp.IsZero() {
		snapshot.Timestamp = now
	}
	if snapshot.Channel == "" {
		snapshot.Channel = "stdout"
	}
	cursor := base64.RawURLEncoding.EncodeToString([]byte(entry.record.ID + ":" + strconv.Itoa(len(entry.logs)+1)))
	if entry.logHeads == nil {
		entry.logHeads = make(map[string]int)
	}
	entry.logs = append(entry.logs, storedFrame{
		LogFrame: snapshot, cursor: cursor, previous: entry.logHeads[snapshot.Channel],
	})
	if len(snapshot.Data) > 0 {
		entry.logHeads[snapshot.Channel] = len(entry.logs)
	}
	entry.notify()
	return cursor
}

func (d *Daemon) lookupProcess(id string, now time.Time) *processEntry {
	d.expireProcesses(now)
	if entry := d.processes[id]; entry != nil {
		return entry
	}
	for _, entry := range d.processes {
		if entry.record.Name == id && entry.record.State != "terminal" {
			return entry
		}
	}
	return nil
}

func (d *Daemon) expireProcesses(now time.Time) {
	for id, entry := range d.processes {
		p := entry.record
		if p.State == "terminal" && p.KeepLogs != "until_cleanup" &&
			(p.KeepLogs == "none" || !now.Before(p.ExitedAt.Add(10*time.Minute))) {
			delete(d.processes, id)
			entry.notify()
		}
	}
}
