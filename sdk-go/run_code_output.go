// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
)

type runCodeOutput struct {
	options RunCodeOptions
	result  RunCodeResult
	stdout  strings.Builder
	stderr  strings.Builder
	setup   strings.Builder
	seen    map[string]struct{}
	rich    richFrameJoiner
	// processID and logger report a rich payload that is not valid JSON.
	processID string
	logger    *slog.Logger
}

func newRunCodeOutput(options RunCodeOptions, processID string, logger *slog.Logger) *runCodeOutput {
	return &runCodeOutput{
		options: options, result: RunCodeResult{Results: []InterpreterOutput{}},
		seen: make(map[string]struct{}), processID: processID, logger: logger,
	}
}

func (o *runCodeOutput) append(frame LogFrame) error {
	if _, duplicate := o.seen[frame.Cursor]; duplicate {
		return nil
	}
	o.seen[frame.Cursor] = struct{}{}
	if o.options.OnLog != nil {
		if err := o.options.OnLog(frame); err != nil {
			return &outputDeliveryError{wrapError(err, "interpreter log callback failed")}
		}
	}
	switch frame.Channel {
	case LogChannelStdout:
		o.stdout.WriteString(frame.Data)
		return writeInterpreterOutput(o.options.Stdout, frame.Data)
	case LogChannelStderr:
		o.stderr.WriteString(frame.Data)
		return writeInterpreterOutput(o.options.Stderr, frame.Data)
	case LogChannelDisplay, LogChannelExecuteResult, LogChannelError:
		for _, payload := range o.rich.push(frame.Channel, frame.Data) {
			if err := o.appendRich(payload); err != nil {
				return err
			}
		}
	case LogChannelSetup:
		// Provisioning narration: exposed by OnLog, and the diagnostic of a failed run.
		o.setup.WriteString(frame.Data)
	case LogChannelPTY, LogChannelUnknown:
		// Future channels are exposed only by OnLog.
	}
	return nil
}

// appendRich delivers one whole rich payload; one that yields no output or
// error is dropped with a warning.
func (o *runCodeOutput) appendRich(payload richPayload) error {
	if payload.dropped {
		o.warnDropped(payload)
		return nil
	}
	var delivered bool
	var err error
	if payload.channel == LogChannelError {
		delivered, err = o.appendError(payload.data)
	} else {
		delivered, err = o.appendOutput(LogFrame{Channel: payload.channel, Data: payload.data})
	}
	if err == nil && !delivered {
		o.warnDropped(payload)
	}
	return err
}

// gap records that retention removed frames before the next one.
func (o *runCodeOutput) gap() {
	for _, payload := range o.rich.gap() {
		o.warnDropped(payload)
	}
}

// dropIncomplete reports the rich payloads still incomplete: the log ended or
// lost frames before their end.
func (o *runCodeOutput) dropIncomplete() {
	for _, payload := range o.rich.flush() {
		o.warnDropped(payload)
	}
}

func (o *runCodeOutput) warnDropped(payload richPayload) {
	if o.logger != nil {
		o.logger.Warn(droppedPayloadWarning,
			slog.String(droppedPayloadChannelKey, string(payload.channel)),
			slog.Int(droppedPayloadBytesKey, len(payload.data)),
			slog.String(droppedPayloadProcessKey, o.processID))
	}
}

func (o *runCodeOutput) appendOutput(frame LogFrame) (bool, error) {
	output, valid, err := parseInterpreterOutput(frame)
	if err != nil || !valid {
		return false, err
	}
	o.result.Results = append(o.result.Results, output)
	if o.options.OnOutput != nil {
		if err = o.options.OnOutput(cloneInterpreterOutput(output)); err != nil {
			return true, &outputDeliveryError{wrapError(err, "interpreter output callback failed")}
		}
	}
	return true, nil
}

func (o *runCodeOutput) appendError(payload string) (bool, error) {
	exception, valid, err := parseInterpreterError(payload)
	if err != nil || !valid {
		return false, err
	}
	o.result.Error = &exception
	if o.options.OnError != nil {
		copyError := exception
		copyError.Traceback = slices.Clone(exception.Traceback)
		if err = o.options.OnError(copyError); err != nil {
			return true, &outputDeliveryError{wrapError(err, "interpreter error callback failed")}
		}
	}
	return true, nil
}

// contextEndedLine is the setup line of a run the sandbox ended failed because
// its context had ended: queued in an explicit context whose kernel exited, or
// that was deleted. The sandbox reports no error code for such a run.
var contextEndedLine = regexp.MustCompile(
	`^code run failed: (?:interpreter context .+ has ended: |session .+ was deleted)`)

// fixedByContextLine is the setup line of a run the sandbox ended failed
// because its cwd or env differed from its context's, found once a concurrent
// run had created the language's shared context.
var fixedByContextLine = regexp.MustCompile(`^code run failed: (?:cwd|env) on code executions is fixed when `)

// setupFailure is the error of a run that ended failed, so the code did not
// run: ErrSessionEnded when its context had ended, ErrUnsupportedOperation
// when its cwd or env differed from the context's, else ErrKernelUnavailable
// (the sandbox could not provision, start or reach the kernel).
func (o *runCodeOutput) setupFailure(processID string) error {
	setup := o.setup.String()
	diagnostic := strings.TrimSpace(setup)
	if diagnostic == "" {
		diagnostic = "the sandbox reported no setup diagnostic"
	}
	message := "the interpreter did not run the code (process " + processID + "): " + diagnostic
	var lines []string
	for line := range strings.Lines(setup) {
		lines = append(lines, strings.TrimSpace(line))
	}
	if slices.ContainsFunc(lines, contextEndedLine.MatchString) {
		return newSDKError(CodeSessionEnded, 410, message)
	}
	if slices.ContainsFunc(lines, fixedByContextLine.MatchString) {
		return newSDKError(CodeUnsupportedOperation, 400, message)
	}
	return newSDKError(CodeKernelUnavailable, 503, message)
}

// complete returns the result of a finished run, with the setup failure of a
// run that ended failed.
func (o *runCodeOutput) complete(processID string, wait WaitResult) (*RunCodeResult, error) {
	result := o.finish(InterpreterProcess{ProcessID: processID, WaitResult: wait})
	if wait.Reason == ProcessReasonFailed {
		return result, o.setupFailure(processID)
	}
	return result, nil
}

// finish returns the result as it stands; every run ends here, so a rich
// payload still incomplete is reported here.
func (o *runCodeOutput) finish(process InterpreterProcess) *RunCodeResult {
	o.dropIncomplete()
	o.result.Process = process
	o.result.Logs = InterpreterLogs{Stdout: o.stdout.String(), Stderr: o.stderr.String()}
	return &o.result
}

func writeInterpreterOutput(writer io.Writer, data string) error {
	if writer == nil {
		return nil
	}
	written, err := io.WriteString(writer, data)
	if err != nil {
		return &outputDeliveryError{wrapError(err, "write interpreter output")}
	}
	if written != len(data) {
		return &outputDeliveryError{wrapError(io.ErrShortWrite, "write interpreter output")}
	}
	return nil
}

func cloneInterpreterOutput(output InterpreterOutput) InterpreterOutput {
	result := output
	result.Data = make(map[string]JSONValue, len(output.Data))
	for mime, value := range output.Data {
		result.Data[mime] = slices.Clone(value)
	}
	result.JSON = slices.Clone(output.JSON)
	result.Text, result.HTML = clonePointer(output.Text), clonePointer(output.HTML)
	result.PNG, result.SVG = clonePointer(output.PNG), clonePointer(output.SVG)
	return result
}
