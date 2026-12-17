// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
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

func richFixtures(frames []richTestFrame) []any {
	fixtures := make([]any, len(frames))
	for index, frame := range frames {
		fixtures[index] = map[string]any{
			"cursor": strconv.Itoa(index + 1), "timestamp": 1, "channel": frame.channel, "data": frame.data,
		}
	}
	return fixtures
}

func richRun(t *testing.T, frames []richTestFrame) (*RunCodeResult, []richDropped) {
	t.Helper()
	routes := interpreterRunRoutes(t)
	routes["GET /processes/p/logs"] = jsonHandler(t, map[string]any{
		"frames": richFixtures(frames), "nextCursor": strconv.Itoa(len(frames)), "eof": true, "truncatedHead": false,
	})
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
		require.Equal(t, "interpreter output dropped: a payload is not valid JSON (cut short or unreadable)", record.Msg)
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

func TestRunCode_whenSplitPayloadHeadIsGone(t *testing.T) {
	// Given
	lost := splitRich("display", richDisplay(t, richPNG(200_000), ""))
	kept := richPNG(100_000)
	// When
	result, warnings := richRun(t, append(lost[2:], splitRich("display", richDisplay(t, kept, ""))...))
	// Then
	require.Equal(t, []string{kept}, richPNGs(result))
	require.Len(t, warnings, len(lost)-2)
	for index, warning := range warnings {
		require.Equal(t, richDropped{Channel: "display", Bytes: len(lost[index+2].data), ProcessID: "p"}, warning)
	}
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

func TestRunCode_whenRichPayloadIsNotJSON(t *testing.T) {
	// When
	result, warnings := richRun(t, []richTestFrame{{"display", "not-json"}, {"display", "null"}, {"display", "[1]"}})
	// Then
	require.Empty(t, result.Results)
	require.Equal(t, []richDropped{{Channel: "display", Bytes: 8, ProcessID: "p"}}, warnings)

	// When
	result, warnings = richRun(t, []richTestFrame{{"display", "null"}, {"display", ""}, {"execute_result", "5"}})
	// Then
	require.Empty(t, result.Results)
	require.Empty(t, warnings)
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
