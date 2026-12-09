// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import "time"

// scheduleEscalation runs under mu, which serializes worker registration with Close.
func (d *Daemon) scheduleEscalation(entry *processEntry, request signalRequest) {
	if d.closing {
		return
	}
	if d.shutdown == nil {
		d.shutdown = make(chan struct{})
	}
	signal := request.EscalateTo
	if signal == "" {
		signal = "SIGKILL"
	}
	timer := time.NewTimer(time.Duration(*request.EscalateAfterMS) * time.Millisecond)
	d.escalations.Add(1)
	go func() {
		defer d.escalations.Done()
		defer timer.Stop()
		select {
		case <-d.shutdown:
			return
		case <-timer.C:
		}
		now := d.currentTime()
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.processes[entry.record.ID] != entry || entry.record.State == "terminal" {
			return
		}
		switch signal {
		case "SIGTERM", "SIGKILL", "SIGINT", "SIGHUP", "SIGQUIT":
			finishProcess(entry, ExitResult{Reason: "signaled", Signal: signal}, now)
		}
	}()
}
