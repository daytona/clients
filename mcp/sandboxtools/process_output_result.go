// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"
)

type outputDetails struct {
	Waited   time.Duration
	OS       OS
	Activity Activity
}

func (o *processOutput) result(p processRecord, details outputDetails) Result {
	next := o.cursor
	next.Mode, next.End = "next", nil
	nextCursor, err := next.encode()
	if err != nil {
		return toolError("INTERNAL_SERVER_ERROR", "could not encode the output cursor")
	}
	var header strings.Builder
	header.WriteString(processOutputHeader(p, details.Waited))
	fmt.Fprintf(&header, "next_cursor: %s\n", nextCursor)
	truncated := o.window.omitted > 0 || (o.cursor.Mode == "omitted" && !o.rangeComplete && o.stopped)
	fmt.Fprintf(&header, "truncated: %t\n", truncated)
	if o.truncatedHead {
		header.WriteString("truncated_head: true\n")
	}
	if truncated {
		omitted, cursorErr := o.omittedCursor()
		if cursorErr != nil {
			return toolError("INTERNAL_SERVER_ERROR", "could not encode the omitted-output cursor")
		}
		fmt.Fprintf(&header, "omitted_cursor: %s\n", omitted)
		header.WriteString(outputSearchHint(details.OS))
	}
	if o.rangeComplete {
		header.WriteString("The remaining output was already shown in the first call's tail.\n")
	}
	if p.State != "terminal" {
		header.WriteString("Still running. Call sandbox_process_logs to read more or wait for it, " +
			"or sandbox_process_kill to stop it.\n")
		header.WriteString(runningActivity(details.Activity))
	}
	token := rand.Text()
	head, tail := o.window.headText(), renderSpans(o.window.tail)
	for stream, name := range []string{"stdout", "stderr"} {
		fmt.Fprintf(&header, "--- %s [%s] ---\n", name, token)
		header.WriteString(head[stream])
		if o.window.cutStreams[stream] {
			fmt.Fprintf(&header, "\n[%s … %d bytes of output cut, from both streams; omitted_cursor reads it …]\n",
				token, o.window.omitted)
		}
		header.WriteString(tail[stream])
		if !strings.HasSuffix(head[stream]+tail[stream], "\n") {
			header.WriteByte('\n')
		}
	}
	return textResult(header.String())
}

func processOutputHeader(p processRecord, waited time.Duration) string {
	var header strings.Builder
	fmt.Fprintf(&header, "process_id: %s\nstatus: %s\n", p.ID, processStatus(p))
	if p.ExitCode != nil {
		fmt.Fprintf(&header, "exit_code: %d\n", *p.ExitCode)
	}
	if p.StartedAt != nil && p.ExitedAt != nil {
		fmt.Fprintf(&header, "duration_seconds: %.3f\n", max(0, p.ExitedAt.Sub(*p.StartedAt).Seconds()))
	}
	fmt.Fprintf(&header, "waited_seconds: %.3f\n", waited.Seconds())
	return header.String()
}

func (o *processOutput) omittedCursor() (string, error) {
	cursor := o.cursor
	if o.window.cut != nil {
		cursor = *o.window.cut
	}
	cursor.Mode = "omitted"
	switch o.cursor.Mode {
	case "omitted":
		cursor.End = o.cursor.End
	case "next":
		end := o.cursor.Position
		if len(o.window.tail) > 0 {
			end = o.window.tail[0].before.Position
		}
		cursor.End = &end
	}
	return cursor.encode()
}

func outputSearchHint(os OS) string {
	switch os {
	case OSWindows:
		return "To search instead, rerun with output saved to a file; use Select-String or Get-Content -Tail " +
			"through sandbox_exec.\n"
	case OSLinux, OSMacOS, OSUnknown:
		return "To search instead, rerun with output saved to a file; use grep or tail through sandbox_exec.\n"
	}
	return ""
}

func runningActivity(activity Activity) string {
	switch activity {
	case ActivityCalls:
		return "Only your calls keep this sandbox active: it is stopped or deleted with this command " +
			"if no call reaches it for its idle timeout.\n"
	case ActivityUnknown:
		return "If this sandbox does not count running processes as activity, it is stopped or deleted " +
			"with this command when no call reaches it for its idle timeout; " +
			"a sandbox_process_logs call keeps it active.\n"
	case ActivityProcess:
		return ""
	}
	return ""
}
