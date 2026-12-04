// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
)

func processMissing() *failure {
	return &failure{Status: 404, Code: "PROCESS_NOT_FOUND", Message: "process not found"}
}

func (d *Daemon) getProcess(w http.ResponseWriter, r *http.Request) {
	now := d.currentTime()
	d.mu.Lock()
	entry := d.lookupProcess(r.PathValue("id"), now)
	var snapshot processDTO
	if entry != nil {
		snapshot = entry.snapshot()
	}
	d.mu.Unlock()
	if entry == nil {
		d.writeFailure(w, r, processMissing())
		return
	}
	d.write(w, r, response{status: 200, media: "application/json", body: encode(d, snapshot)})
}

func (d *Daemon) listProcesses(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	switch query.Get("state") {
	case "", "all", "running", "terminal":
	default:
		d.writeFailure(w, r, &failure{Status: 400, Code: "BAD_REQUEST", Message: "invalid process state filter"})
		return
	}
	now := d.currentTime()
	d.mu.Lock()
	d.expireProcesses(now)
	items := make([]processDTO, 0, len(d.processes))
	for _, entry := range d.processes {
		if matchesProcess(entry.record, query) {
			items = append(items, entry.snapshot())
		}
	}
	d.mu.Unlock()
	slices.SortFunc(items, func(a, b processDTO) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	d.write(w, r, response{status: 200, media: "application/json", body: encode(d, processList{Items: items})})
}

func matchesProcess(p Process, query url.Values) bool {
	filters := map[string]string{
		"kind": p.Kind, "name": p.Name, "sessionId": p.SessionID, "tag": p.Tag,
	}
	for key, value := range filters {
		if query.Has(key) && query.Get(key) != value {
			return false
		}
	}
	if state := query.Get("state"); state != "" && state != "all" && state != p.State {
		return false
	}
	if pid := query.Get("pid"); pid != "" {
		return p.PID != nil && pid == strconv.FormatInt(int64(*p.PID), 10)
	}
	return true
}

func (d *Daemon) deleteProcess(w http.ResponseWriter, r *http.Request) {
	now := d.currentTime()
	d.mu.Lock()
	entry := d.lookupProcess(r.PathValue("id"), now)
	var err *failure
	switch {
	case entry == nil:
		err = processMissing()
	case entry.record.System:
		err = &failure{Status: 403, Code: "PROTECTED_PROCESS", Message: "protected system process"}
	case entry.record.State != "terminal":
		err = &failure{Status: 400, Code: "UNSUPPORTED_OPERATION", Message: "process is still running"}
	default:
		delete(d.processes, entry.record.ID)
		entry.notify()
	}
	d.mu.Unlock()
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	d.write(w, r, response{status: 204})
}
