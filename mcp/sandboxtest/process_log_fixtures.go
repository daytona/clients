// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

// SetURLSafeLogBase64 selects the legacy URL-safe, unpadded base64 alphabet for
// encoded log pages, including inline create pages. False restores standard base64.
func (d *Daemon) SetURLSafeLogBase64(enabled bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.urlSafeLogBase64 = enabled
}

// EvictLogsThrough discards frames up to and including cursor. Responses expose
// cursor as firstAvailableCursor: a reader resumes after that exclusive cursor.
func (d *Daemon) EvictLogsThrough(id, cursor string) {
	d.t.Helper()
	now := d.currentTime()
	d.mu.Lock()
	defer d.mu.Unlock()
	entry := d.lookupProcess(id, now)
	if entry == nil {
		d.t.Errorf("EvictLogsThrough: unknown process %q", id)
		return
	}
	index, err := entry.cursorIndex(cursor)
	if err != nil {
		d.t.Errorf("EvictLogsThrough: %v", err)
		return
	}
	for i := entry.retainedFrom; i < index; i++ {
		entry.logs[i].Data = nil
	}
	entry.retainedFrom = max(entry.retainedFrom, index)
	entry.notify()
}

// AfterLogPage queues a one-shot callback after the next successful page is
// snapshotted but before it is returned. Callbacks run without the fixture lock,
// so they may append a late frame or finish the process to reproduce read races.
// Repeated calls queue callbacks for successive page responses.
func (d *Daemon) AfterLogPage(id string, callback func()) {
	d.t.Helper()
	now := d.currentTime()
	d.mu.Lock()
	defer d.mu.Unlock()
	entry := d.lookupProcess(id, now)
	if entry == nil {
		d.t.Errorf("AfterLogPage: unknown process %q", id)
		return
	}
	entry.afterLogPages = append(entry.afterLogPages, callback)
}

func (d *Daemon) afterLogPage(id string) {
	now := d.currentTime()
	d.mu.Lock()
	entry := d.lookupProcess(id, now)
	var callback func()
	if entry != nil && len(entry.afterLogPages) > 0 {
		callback = entry.afterLogPages[0]
		entry.afterLogPages[0] = nil
		entry.afterLogPages = entry.afterLogPages[1:]
	}
	d.mu.Unlock()
	if callback != nil {
		callback()
	}
}
