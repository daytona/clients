// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// A rich output the sandbox splits across log frames comes back whole.
// Shared with the Python SDK's test_interpreter_rich_frames.py and the
// TypeScript SDK's interpreter-rich-frames.test.ts.

// richFrameBytes is the sandbox's log frame size: a larger payload is split
// into frames of this many bytes, and a character cut at a boundary moves to
// the next frame.
const richFrameBytes = 65536

type richTestFrame struct {
	channel string
	data    string
}

// splitRich returns the frames the sandbox writes for one payload: byte
// chunks, read as text.
func splitRich(channel, payload string) []richTestFrame {
	var frames []richTestFrame
	carry := ""
	for start := 0; start < len(payload); start += richFrameBytes {
		chunk := carry + payload[start:min(start+richFrameBytes, len(payload))]
		cut := len(chunk)
		for cut > 0 && !utf8.ValidString(chunk[:cut]) {
			cut--
		}
		frames = append(frames, richTestFrame{channel: channel, data: chunk[:cut]})
		carry = chunk[cut:]
	}
	return frames
}

func richPNG(size int) string {
	raw := make([]byte, size)
	for index := range raw {
		raw[index] = byte(index % 251)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func richDisplay(t *testing.T, image, text string) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{"image/png": image, "text/plain": text})
	require.NoError(t, err)
	return string(encoded)
}

func richFixtures(frames []richTestFrame, first int) []any {
	fixtures := make([]any, len(frames))
	for index, frame := range frames {
		fixtures[index] = map[string]any{
			"cursor": strconv.Itoa(first + index), "timestamp": 1, "channel": frame.channel, "data": frame.data,
		}
	}
	return fixtures
}

func richRun(t *testing.T, frames []richTestFrame) (*RunCodeResult, []richDropped) {
	t.Helper()
	return richRunLog(t, frames, false, 0)
}

// richRunLog runs against a log of frames, read in pages of pageSize frames
// (one page when zero); truncatedHead: retention removed the log's head, which
// every page reports.
func richRunLog(t *testing.T, frames []richTestFrame, truncatedHead bool, pageSize int) (*RunCodeResult, []richDropped) {
	t.Helper()
	if pageSize == 0 {
		pageSize = max(len(frames), 1)
	}
	routes := interpreterRunRoutes(t)
	routes["GET /processes/p/logs"] = func(w http.ResponseWriter, request *http.Request) {
		after := 0
		if cursor := request.URL.Query().Get("cursor"); cursor != "" {
			var err error
			if after, err = strconv.Atoi(cursor); err != nil {
				t.Errorf("cursor %q: %v", cursor, err)
				return
			}
		}
		items := frames[after:min(after+pageSize, len(frames))]
		writeJSON(t, w, map[string]any{
			"frames": richFixtures(items, after+1), "nextCursor": strconv.Itoa(after + len(items)),
			"eof": after+len(items) == len(frames), "truncatedHead": truncatedHead,
		})
	}
	return richRunRoutes(t, routes, nil)
}

// richDropped is one logged warning for a dropped rich payload.
type richDropped struct {
	Channel   string `json:"channel"`
	Bytes     int    `json:"bytes"`
	ProcessID string `json:"processId"`
}

func richRunRoutes(t *testing.T, routes map[string]http.HandlerFunc, options *RunCodeOptions) (*RunCodeResult, []richDropped) {
	t.Helper()
	fake := newFakeServer(t, routes)
	var logs bytes.Buffer
	client := newTestClient(t, fake.Server, WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	sandbox, err := client.newSandbox(sandboxInit{
		Info:    SandboxInfo{ID: "sbx"},
		Options: GetSandboxOptions{ToolboxURL: fake.Server.URL, AccessToken: "sandbox-fixture"},
	})
	require.NoError(t, err)
	result, err := sandbox.RunCode(t.Context(), "plot()", options)
	require.NoError(t, err)
	var warnings []richDropped
	for line := range strings.Lines(logs.String()) {
		var record struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
			richDropped
		}
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		require.Equal(t, "WARN", record.Level)
		require.Equal(t, "interpreter output dropped: a payload was cut short, larger than 32 MiB, or not an output object", record.Msg)
		warnings = append(warnings, record.richDropped)
	}
	return result, warnings
}

func richPNGs(result *RunCodeResult) []string {
	images := make([]string, len(result.Results))
	for index, output := range result.Results {
		if output.PNG != nil {
			images[index] = *output.PNG
		}
	}
	return images
}

func TestRunCode_whenDisplaySplitAcrossFrames(t *testing.T) {
	for _, size := range []int{64 * 1024, 128 * 1024, 1024 * 1024} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			// Given
			image := richPNG(size)
			frames := splitRich("display", richDisplay(t, image, "<Figure>"))
			require.Greater(t, len(frames), 1)
			// When
			result, warnings := richRun(t, append(frames, richTestFrame{"execute_result", `{"text/plain":"42"}`}))
			// Then
			require.Empty(t, warnings)
			require.Equal(t, []string{image, ""}, richPNGs(result))
			require.Equal(t, "<Figure>", *result.Results[0].Text)
			require.Equal(t, "42", *result.Results[1].Text)
			require.False(t, result.Results[0].IsMainResult)
			require.True(t, result.Results[1].IsMainResult)
		})
	}
}

func TestRunCode_whenSplitPayloadHasStructureInsideStrings(t *testing.T) {
	// Given
	text := strings.Repeat(`{"a": [1, "}"]} \" \\ `+"\u00e9\u4e2d\U0001f600", 9000)
	payload, err := json.Marshal(map[string]any{"text/plain": text, "application/json": map[string]any{"k": []string{text[:100]}}})
	require.NoError(t, err)
	frames := splitRich("execute_result", string(payload))
	require.Greater(t, len(frames), 2)
	// When
	result, _ := richRun(t, frames)
	// Then
	require.Len(t, result.Results, 1)
	require.Equal(t, text, *result.Results[0].Text)
	expected, err := json.Marshal(map[string]any{"k": []string{text[:100]}})
	require.NoError(t, err)
	require.JSONEq(t, string(expected), string(result.Results[0].JSON))
}

func TestRunCode_whenSplitOutputsFollowEachOther(t *testing.T) {
	// Given
	first, second, small := richPNG(70_000), richPNG(200_000), richPNG(10)
	// An output that fills its frames exactly is followed by another one.
	exact := richDisplay(t, small, strings.Repeat("x", richFrameBytes*2-len(richDisplay(t, small, ""))))
	require.Len(t, exact, richFrameBytes*2)
	frames := append(splitRich("display", richDisplay(t, first, "")), splitRich("display", exact)...)
	frames = append(frames, splitRich("display", richDisplay(t, second, ""))...)
	// When
	result, _ := richRun(t, frames)
	// Then
	require.Equal(t, []string{first, small, second}, richPNGs(result))
}

func TestRunCode_whenOtherChannelsInterleaveSplitPayload(t *testing.T) {
	// Given
	image := richPNG(150_000)
	pieces := splitRich("display", richDisplay(t, image, ""))
	frames := append([]richTestFrame{pieces[0], {"stdout", "a\n"}, pieces[1], {"stderr", "b\n"}}, pieces[2:]...)
	// When
	result, _ := richRun(t, frames)
	// Then
	require.Equal(t, []string{image}, richPNGs(result))
	require.Equal(t, InterpreterLogs{Stdout: "a\n", Stderr: "b\n"}, result.Logs)
}

func TestRunCode_whenErrorSplitAcrossFrames(t *testing.T) {
	// Given
	traceback := make([]string, 200)
	for index := range traceback {
		traceback[index] = "line " + strings.Repeat("x", 1000)
	}
	payload, err := json.Marshal(map[string]any{"ename": "ValueError", "evalue": "big", "traceback": traceback})
	require.NoError(t, err)
	// When
	result, _ := richRun(t, splitRich("error", string(payload)))
	// Then
	require.Equal(t, &InterpreterError{Name: "ValueError", Value: "big", Traceback: traceback}, result.Error)
}

func richBytes(frames []richTestFrame) int {
	total := 0
	for _, frame := range frames {
		total += len(frame.data)
	}
	return total
}

func TestRunCode_whenSplitPayloadHeadIsGone(t *testing.T) {
	// Given
	lost := splitRich("display", richDisplay(t, richPNG(200_000), ""))
	kept := richPNG(100_000)
	// When
	result, warnings := richRunLog(t, append(lost[2:], splitRich("display", richDisplay(t, kept, ""))...), true, 0)
	// Then
	require.Equal(t, []string{kept}, richPNGs(result))
	require.Equal(t, []richDropped{{Channel: "display", Bytes: richBytes(lost[2:]), ProcessID: "p"}}, warnings)
}

func TestRunCode_whenTailStartsWithBraceInsideString(t *testing.T) {
	// Given: the surviving tail starts at a `{` inside a string and has an odd
	// number of quotes; read as a head, every later output would be inside a
	// string.
	frames := make([]richTestFrame, 0, 4)
	frames = append(frames, richTestFrame{"display", `{ unbalanced brace in text"}`})
	for index := range 3 {
		frames = append(frames, richTestFrame{"display", fmt.Sprintf(`{"text/plain":"ok%d"}`, index)})
	}
	// When
	result, warnings := richRunLog(t, frames, true, 0)
	// Then
	texts := make([]string, len(result.Results))
	for index, output := range result.Results {
		texts[index] = *output.Text
	}
	require.Equal(t, []string{"ok0", "ok1", "ok2"}, texts)
	require.Equal(t, []richDropped{{Channel: "display", Bytes: 28, ProcessID: "p"}}, warnings)
}

func TestRunCode_whenGapIsFollowedByBraceTailAndBracesAtFrameStarts(t *testing.T) {
	// Given: every frame of the second output but its first starts with `{`
	// inside its text.
	first := richDisplay(t, richPNG(150_000), "")
	head := `{"text/html":"`
	html := strings.Repeat("y", richFrameBytes-len(head)) + strings.Repeat("{"+strings.Repeat("x", richFrameBytes-1), 2) + "{tail}"
	styled, err := json.Marshal(map[string]string{"text/html": html})
	require.NoError(t, err)
	styledFrames := splitRich("display", string(styled))
	for _, frame := range styledFrames[1:] {
		require.True(t, strings.HasPrefix(frame.data, "{"))
	}
	frames := append([]richTestFrame{{"display", `{"text/html":"a{"`}}, splitRich("display", first)...)
	// When
	result, warnings := richRunLog(t, append(frames, styledFrames...), true, 0)
	// Then
	var decoded map[string]string
	require.NoError(t, json.Unmarshal([]byte(first), &decoded))
	require.Equal(t, []string{decoded["image/png"], ""}, richPNGs(result))
	require.Equal(t, html, *result.Results[1].HTML)
	require.Len(t, warnings, 1)
}

func TestRunCode_whenSplitOutputSpansPagesOfTruncatedLog(t *testing.T) {
	// Given
	lost := splitRich("display", richDisplay(t, richPNG(200_000), ""))
	kept := richPNG(300_000)
	// When
	result, warnings := richRunLog(t, append(lost[1:], splitRich("display", richDisplay(t, kept, ""))...), true, 2)
	// Then
	require.Equal(t, []string{kept}, richPNGs(result))
	require.Len(t, warnings, 1)
}

func TestRunCode_whenSplitPayloadIsCutShort(t *testing.T) {
	// Given
	frames := splitRich("display", richDisplay(t, richPNG(100_000), ""))
	kept := 0
	for _, frame := range frames[:len(frames)-1] {
		kept += len(frame.data)
	}
	// When
	result, warnings := richRun(t, append([]richTestFrame{{"execute_result", `{"text/plain":"1"}`}}, frames[:len(frames)-1]...))
	// Then
	require.Len(t, result.Results, 1)
	require.Equal(t, []richDropped{{Channel: "display", Bytes: kept, ProcessID: "p"}}, warnings)
}

func TestRunCode_whenRichPayloadIsNotAnOutputObject(t *testing.T) {
	// When
	result, warnings := richRun(t, []richTestFrame{
		{"display", "not-json"}, {"display", "null"}, {"display", ""}, {"execute_result", "[1]"}, {"error", "5"},
	})
	// Then
	require.Empty(t, result.Results)
	require.Nil(t, result.Error)
	require.Equal(t, []richDropped{
		{Channel: "display", Bytes: 8, ProcessID: "p"},
		{Channel: "display", Bytes: 4, ProcessID: "p"},
		{Channel: "execute_result", Bytes: 3, ProcessID: "p"},
		{Channel: "error", Bytes: 1, ProcessID: "p"},
	}, warnings)
}

func TestRichFrameJoiner_whenPayloadPassesSizeLimit(t *testing.T) {
	joiner := richFrameJoiner{maxPayload: 10}
	require.Empty(t, joiner.push(LogChannelDisplay, `{"a":"`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"a":"xxxxxx`, true}}, joiner.push(LogChannelDisplay, "xxxxxx"))
	// Out of step: a tail starting with `{` is a candidate, not a payload,
	// until a frame completes as JSON.
	require.Empty(t, joiner.push(LogChannelDisplay, `{"}`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"}`, true}, {LogChannelDisplay, `{"b":1}`, false}},
		joiner.push(LogChannelDisplay, `{"b":1}`))
	require.Empty(t, joiner.push(LogChannelDisplay, `{"c":"`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"c":"`, true}}, joiner.flush())
}

func TestRichFrameJoiner_whenPayloadEndsPastSizeLimit(t *testing.T) {
	joiner := richFrameJoiner{maxPayload: 10}
	// Crossing the limit on its last frame: dropped, and the channel stays in step.
	require.Empty(t, joiner.push(LogChannelDisplay, `{"a":"`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"a":"xxxx"}`, true}}, joiner.push(LogChannelDisplay, `xxxx"}`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"b":1}`, false}}, joiner.push(LogChannelDisplay, `{"b":1}`))
	// The same after a gap, on the frame that puts the channel back in step.
	require.Empty(t, joiner.gap())
	require.Empty(t, joiner.push(LogChannelDisplay, `{"c":"`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"c":"xxxx"}`, true}}, joiner.push(LogChannelDisplay, `xxxx"}`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"d":1}`, false}}, joiner.push(LogChannelDisplay, `{"d":1}`))
}

func TestRichFrameJoiner_whenCandidatesPassLimit(t *testing.T) {
	var joiner richFrameJoiner
	joiner.gap()
	head := `{"k":`
	for range richMaxCandidates {
		require.Empty(t, joiner.push(LogChannelDisplay, head))
	}
	// One more candidate than the limit: the oldest frame cannot be a payload
	// any more and is dropped.
	require.Equal(t, []richPayload{{LogChannelDisplay, head, true}}, joiner.push(LogChannelDisplay, head))
	require.Equal(t, []richPayload{
		{LogChannelDisplay, strings.Repeat(head, richMaxCandidates), true},
		{LogChannelDisplay, `{"z":1}`, false},
	}, joiner.push(LogChannelDisplay, `{"z":1}`))
}

func TestRichFrameJoiner_whenPayloadClosesBeforeFrameEnds(t *testing.T) {
	var joiner richFrameJoiner
	require.Equal(t, []richPayload{{LogChannelError, `{"a":1} {"b"`, true}}, joiner.push(LogChannelError, `{"a":1} {"b"`))
	require.Empty(t, joiner.push(LogChannelError, "tail"))
	require.Equal(t, []richPayload{{LogChannelError, "tail", true}, {LogChannelError, `{"c":2}`, false}},
		joiner.push(LogChannelError, `{"c":2}`))
	require.Equal(t, []richPayload{{LogChannelError, "  ", false}}, joiner.push(LogChannelError, "  "))
}

func TestRichFrameJoiner_whenGap(t *testing.T) {
	var joiner richFrameJoiner
	require.Empty(t, joiner.push(LogChannelDisplay, `{"a":"x`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"a":"x`, true}}, joiner.gap())
	require.Empty(t, joiner.push(LogChannelExecuteResult, "rest of it"))
	require.Equal(t, []richPayload{{LogChannelExecuteResult, "rest of it", true}, {LogChannelExecuteResult, `{"b":2}`, false}},
		joiner.push(LogChannelExecuteResult, `{"b":2}`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"c":3}`, false}}, joiner.push(LogChannelDisplay, `{"c":3}`))
}

func TestRichFrameJoiner_completesPayloadsInOrderPerChannel(t *testing.T) {
	var joiner richFrameJoiner
	require.Empty(t, joiner.push(LogChannelDisplay, `{"a":"x`))
	require.Empty(t, joiner.push(LogChannelError, `{"ename":`))
	require.Equal(t, []richPayload{{LogChannelDisplay, `{"a":"x\""}`, false}}, joiner.push(LogChannelDisplay, `\""}`))
	require.Equal(t, []richPayload{{LogChannelDisplay, "  ", false}}, joiner.push(LogChannelDisplay, "  "))
	require.Equal(t, []richPayload{{LogChannelError, `{"ename":`, true}}, joiner.flush())
	require.Empty(t, joiner.flush())
}

func TestRunCode_whenStreamingSplitPayload(t *testing.T) {
	// Given
	image := richPNG(150_000)
	frames := splitRich("display", richDisplay(t, image, ""))
	lost := splitRich("display", richDisplay(t, richPNG(100_000), ""))
	var stream strings.Builder
	write := func(cursor int, frame richTestFrame) {
		encoded, err := json.Marshal(map[string]any{"timestamp": 1, "channel": frame.channel, "data": frame.data})
		require.NoError(t, err)
		fmt.Fprintf(&stream, "event: log\nid: %d\ndata: %s\n\n", cursor, encoded)
	}
	for index, frame := range frames {
		write(index+1, frame)
	}
	// The log loses frames in the middle of the next payload.
	write(10, lost[0])
	stream.WriteString(`event: warning` + "\nid: 11\ndata: " +
		`{"message":"frames expired","firstAvailableCursor":"12"}` + "\n\n")
	write(12, lost[len(lost)-1])
	write(13, richTestFrame{"execute_result", `{"text/plain":"done"}`})
	stream.WriteString("event: eof\nid: 13\ndata: {}\n\n")
	routes := interpreterRunRoutes(t)
	routes["GET /processes/p/logs"] = func(w http.ResponseWriter, _ *http.Request) {
		interpreterSSE(t, w, stream.String())
	}
	var delivered []InterpreterOutput
	// When
	result, warnings := richRunRoutes(t, routes, &RunCodeOptions{
		OnOutput: func(output InterpreterOutput) error { delivered = append(delivered, output); return nil },
	})
	// Then
	require.Equal(t, []string{image, ""}, richPNGs(result))
	require.Len(t, delivered, 2)
	require.Equal(t, image, *delivered[0].PNG)
	require.Equal(t, []richDropped{
		{Channel: "display", Bytes: len(lost[0].data), ProcessID: "p"},
		{Channel: "display", Bytes: len(lost[len(lost)-1].data), ProcessID: "p"},
	}, warnings)
}

func TestRunCode_whenDeliveryFailsWithPayloadOpen(t *testing.T) {
	// Given: a display payload is still open when the output callback fails.
	failure := errors.New("delivery failed")
	waitStarted := make(chan struct{})
	routes := interpreterRunRoutes(t)
	routes["GET /processes/p/wait"] = func(_ http.ResponseWriter, r *http.Request) {
		close(waitStarted)
		<-r.Context().Done()
	}
	routes["GET /processes/p/logs"] = func(w http.ResponseWriter, _ *http.Request) {
		<-waitStarted
		interpreterSSE(t, w, "event: log\nid: 1\ndata: "+`{"timestamp":1,"channel":"display","data":"{\"image/png\":\"AAAA"}`+"\n\n"+
			"event: log\nid: 2\ndata: "+`{"timestamp":1,"channel":"execute_result","data":"{\"text/plain\":\"1\"}"}`+"\n\n")
	}
	fake := newFakeServer(t, routes)
	var logs bytes.Buffer
	client := newTestClient(t, fake.Server, WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	sandbox, err := client.newSandbox(sandboxInit{
		Info:    SandboxInfo{ID: "sbx"},
		Options: GetSandboxOptions{ToolboxURL: fake.Server.URL, AccessToken: "sandbox-fixture"},
	})
	require.NoError(t, err)
	// When
	_, err = sandbox.RunCode(t.Context(), "1", &RunCodeOptions{OnOutput: func(InterpreterOutput) error { return failure }})
	// Then
	require.ErrorIs(t, err, failure)
	var record struct {
		Msg string `json:"msg"`
		richDropped
	}
	require.NoError(t, json.Unmarshal(logs.Bytes(), &record))
	require.Equal(t, droppedPayloadWarning, record.Msg)
	require.Equal(t, richDropped{Channel: "display", Bytes: len(`{"image/png":"AAAA`), ProcessID: "p"}, record.richDropped)
}
