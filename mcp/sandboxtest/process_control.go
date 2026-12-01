// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type signalRequest struct {
	Signal          string `json:"signal"`
	EscalateTo      string `json:"escalateTo"`
	EscalateAfterMS *int64 `json:"escalateAfterMs"`
}

func (d *Daemon) signalProcess(w http.ResponseWriter, r *http.Request) {
	var request signalRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		d.writeFailure(w, r, &failure{Status: 422, Code: "UNPROCESSABLE_ENTITY", Message: "invalid signal body"})
		return
	}
	if request.Signal == "" {
		request.Signal = "SIGTERM"
	}
	if err := validateSignalRequest(request); err != nil {
		d.writeFailure(w, r, err)
		return
	}
	now := d.currentTime()
	d.mu.Lock()
	entry := d.lookupProcess(r.PathValue("id"), now)
	err := checkSignal(entry, request)
	if err == nil {
		switch request.Signal {
		case "SIGTERM", "SIGKILL", "SIGINT", "SIGHUP", "SIGQUIT":
			finishProcess(entry, ExitResult{Reason: "signaled", Signal: request.Signal}, now)
		}
		if request.EscalateAfterMS != nil && entry.record.State != "terminal" {
			d.scheduleEscalation(entry, request)
		}
	}
	d.mu.Unlock()
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	d.write(w, r, response{status: 204})
}

func validateSignalRequest(request signalRequest) *failure {
	bad := &failure{Status: 400, Code: "BAD_REQUEST", Message: "invalid signal"}
	if !validSignal(request.Signal) || (request.EscalateTo != "" && !validSignal(request.EscalateTo)) {
		return bad
	}
	if request.EscalateAfterMS != nil && (*request.EscalateAfterMS < 0 || *request.EscalateAfterMS > 600000) {
		return bad
	}
	return nil
}

func checkSignal(entry *processEntry, request signalRequest) *failure {
	if entry == nil {
		return processMissing()
	}
	p := entry.record
	switch {
	case p.System:
		return &failure{Status: 403, Code: "PROTECTED_PROCESS", Message: "protected system process"}
	case p.State == "terminal":
		return &failure{Status: 409, Code: "PROCESS_TERMINAL", Message: "process has already exited"}
	case p.Kind == "code":
		if request.Signal != "SIGINT" || request.EscalateTo != "" || request.EscalateAfterMS != nil {
			return &failure{Status: 400, Code: "UNSUPPORTED_OPERATION", Message: "code takes SIGINT without escalation"}
		}
		if p.SessionID == "" {
			return &failure{
				Status: 400, Code: "UNSUPPORTED_OPERATION",
				Message: "code execution has not reached a kernel session yet",
			}
		}
		if p.State == "starting" {
			return &failure{
				Status: 400, Code: "UNSUPPORTED_OPERATION",
				Message: "only the active code member can be interrupted",
			}
		}
	case p.PID == nil && p.SessionID == "":
		return &failure{Status: 409, Code: "PROCESS_TERMINAL", Message: "process has no pid yet"}
	}
	return nil
}

func validSignal(signal string) bool {
	switch signal {
	case "SIGTERM", "SIGKILL", "SIGINT", "SIGHUP", "SIGQUIT", "SIGUSR1", "SIGUSR2", "SIGSTOP", "SIGCONT":
		return true
	default:
		return false
	}
}

func (d *Daemon) waitProcess(w http.ResponseWriter, r *http.Request) {
	hold, err := milliseconds(r.URL.Query(), "timeoutMs", time.Minute)
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	result, waitErr := d.awaitProcess(r.Context(), r.PathValue("id"), hold)
	if r.Context().Err() != nil {
		return
	}
	if waitErr != nil {
		d.writeFailure(w, r, waitErr)
		return
	}
	d.write(w, r, response{status: 200, media: "application/json", body: encode(d, result)})
}

func (d *Daemon) awaitProcess(ctx context.Context, id string, hold time.Duration) (ExitResult, *failure) {
	var timeout <-chan time.Time
	if hold > 0 {
		timer := time.NewTimer(hold)
		defer timer.Stop()
		timeout = timer.C
	}
	for {
		now := d.currentTime()
		d.mu.Lock()
		entry := d.lookupProcess(id, now)
		if entry == nil {
			d.mu.Unlock()
			return ExitResult{}, processMissing()
		}
		record, changed := cloneProcess(entry.record), entry.changed
		d.mu.Unlock()
		if record.State == "terminal" {
			return ExitResult{Reason: record.Reason, ExitCode: record.ExitCode, Signal: record.Signal}, nil
		}
		select {
		case <-ctx.Done():
			return ExitResult{}, nil
		case <-timeout:
			return ExitResult{Reason: "timed_out"}, nil
		case <-changed:
		}
	}
}

func milliseconds(query url.Values, name string, fallback time.Duration) (time.Duration, *failure) {
	if !query.Has(name) {
		return fallback, nil
	}
	value, err := strconv.ParseInt(query.Get(name), 10, 64)
	if err != nil || value < 0 || value > math.MaxInt64/int64(time.Millisecond) {
		return 0, &failure{Status: 400, Code: "BAD_REQUEST", Message: "invalid millisecond timeout"}
	}
	return time.Duration(value) * time.Millisecond, nil
}
