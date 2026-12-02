// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const processRecordTestBase = `"id":"record","kind":"exec","state":"running","createdAt":"2026-01-01T00:00:00Z","truncatedHead":false`

func TestProcessRecordCommand_whenSourceExceedsPrefix(t *testing.T) {
	for _, tc := range []struct {
		name, fields, want string
	}{
		{"shell", `"shellCommand":"` + strings.Repeat("界", 300) + `"`, strings.Repeat("界", 200)},
		{"argv", `"argv":["echo","` + strings.Repeat("界", 300) + `","ignored"]`, "echo " + strings.Repeat("界", 195)},
		{"code", `"code":"first\r\nsecond"`, "first"},
		{"precedence", `"code":"code","argv":["argv"],"shellCommand":"shell"`, "shell"},
		{"null shell", `"shellCommand":null,"argv":["echo","ok"]`, "echo ok"},
		{"null argv", `"argv":null,"code":"code\nignored"`, "code"},
		{"empty argv", `"argv":["","arg"]`, " arg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			scanner := newJSONScanner(strings.NewReader("{" + processRecordTestBase + "," + tc.fields + "}"))
			// When
			record, err := scanProcessRecord(scanner, nil)
			// Then
			require.NoError(t, err)
			require.NoError(t, scanner.finish())
			require.Equal(t, tc.want, record.Command)
		})
	}
}

func TestProcessRecord_whenMetadataIsMalformed(t *testing.T) {
	for _, field := range []string{
		`"state":"future"`, `"state":"terminal"`, `"reason":"future"`, `"kind":"future"`,
		`"id":"../escape"`, `"id":null`, `"createdAt":null`, `"createdAt":"invalid"`,
		`"name":"../escape"`, `"sessionId":"/session"`, `"pid":1.2`, `"pid":2147483648`,
		`"exitCode":2147483648`, `"startedAt":"invalid"`, `"system":null`, `"system":"true"`,
		`"shellCommand":["wrong"]`, `"argv":["ok",null]`,
	} {
		t.Run(field, func(t *testing.T) {
			// Given
			var fields, override map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte("{"+processRecordTestBase+"}"), &fields))
			require.NoError(t, json.Unmarshal([]byte("{"+field+"}"), &override))
			for key, value := range override {
				fields[key] = value
			}
			raw, marshalErr := json.Marshal(fields)
			require.NoError(t, marshalErr)
			scanner := newJSONScanner(strings.NewReader(string(raw)))
			// When
			_, err := scanProcessRecord(scanner, nil)
			// Then
			require.Error(t, err)
		})
	}
}

func TestProcessRecord_whenTerminalPreservesMetadata(t *testing.T) {
	for _, reason := range []string{"exited", "signaled", "timed_out", "lost", "failed"} {
		t.Run(reason, func(t *testing.T) {
			// Given
			fields := `,"reason":"` + reason + `","exitCode":0,"pid":null,` +
				`"startedAt":"2026-01-01T00:00:01Z","exitedAt":"2026-01-01T00:00:02Z",` +
				`"truncatedHead":true,"firstAvailableCursor":"first","lastCursor":"last","sessionId":"session"}`
			base := strings.Replace(processRecordTestBase, `"state":"running"`, `"state":"terminal"`, 1)
			base = strings.TrimSuffix(base, `,"truncatedHead":false`)
			scanner := newJSONScanner(strings.NewReader("{" + base + fields))
			// When
			record, err := scanProcessRecord(scanner, nil)
			// Then
			require.NoError(t, err)
			require.Equal(t, reason, processStatus(record))
			require.Equal(t, 0, *record.ExitCode)
			require.Nil(t, record.PID)
			require.Equal(t, time.Second, record.ExitedAt.Sub(*record.StartedAt))
			require.Equal(t, "session", record.SessionID)
			require.Equal(t, "first", record.FirstAvailableCursor)
			require.Equal(t, "last", record.LastCursor)
			require.True(t, record.TruncatedHead)
		})
	}
}

func TestProcessRecord_whenLogsCallbackConsumesInlinePage(t *testing.T) {
	// Given
	scanner := newJSONScanner(strings.NewReader("{" + processRecordTestBase + `,"logs":{"frames":[]},"name":"after"}`))
	var logs struct {
		Frames []json.RawMessage `json:"frames"`
	}
	// When
	record, err := scanProcessRecord(scanner, func(s *jsonScanner) error {
		raw, scanErr := s.value(1024)
		if scanErr != nil {
			return scanErr
		}
		return json.Unmarshal(raw, &logs)
	})
	// Then
	require.NoError(t, err)
	require.NoError(t, scanner.finish())
	require.NotNil(t, logs.Frames)
	require.Equal(t, "after", record.Name)
}

func TestProcessRecord_whenUnknownOrUnconsumedLogsExceedMemberLimit(t *testing.T) {
	for _, key := range []string{"unknown", "logs"} {
		t.Run(key, func(t *testing.T) {
			// Given
			scanner := newJSONScanner(strings.NewReader("{" + processRecordTestBase + `,"` + key + `":"` +
				strings.Repeat("x", processMemberLimit+1) + `"}`))
			// When
			_, err := scanProcessRecord(scanner, nil)
			// Then
			require.ErrorIs(t, err, errJSONValueLimit)
			require.LessOrEqual(t, cap(scanner.raw), processMemberLimit)
		})
	}
}

func TestProcessListScanner_whenSystemOrUnknownMembersAppear(t *testing.T) {
	// Given
	visible := strings.Replace(processRecordTestBase, `"id":"record"`, `"id":"visible"`, 1)
	scanner := newJSONScanner(strings.NewReader(`{"future":true,"items":[{` + processRecordTestBase +
		`,"system":true},{` + visible + `}]}`))
	var ids []string
	// When
	err := scanProcessList(scanner, func(p processRecord) error {
		ids = append(ids, p.ID)
		return nil
	})
	// Then
	require.NoError(t, err)
	require.Equal(t, []string{"visible"}, ids)
}

func TestProcessListScanner_whenUnknownTopLevelValueExceedsBound(t *testing.T) {
	// Given
	scanner := newJSONScanner(strings.NewReader(`{"future":"` + strings.Repeat("x", processMemberLimit+1) + `","items":[]}`))
	// When
	err := scanProcessList(scanner, func(processRecord) error {
		t.Fatal("should not reach an item")
		return nil
	})
	// Then
	require.ErrorIs(t, err, errJSONValueLimit)
}

func TestProcessRecord_whenTruncatedHeadIsMissingRejectsRecord(t *testing.T) {
	// Given
	scanner := newJSONScanner(strings.NewReader(`{"id":"record","kind":"exec","state":"running","createdAt":"2026-01-01T00:00:00Z"}`))
	// When
	_, err := scanProcessRecord(scanner, nil)
	// Then
	require.Error(t, err)
}
