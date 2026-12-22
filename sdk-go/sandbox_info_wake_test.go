// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.daytona.com/sdk/v2/internal/events"
)

func parseWakeDetail(t *testing.T, fields map[string]any) (sandboxObservation, error) {
	t.Helper()
	detail := sandboxFixture("sbx")
	for key, value := range fields {
		detail[key] = value
	}
	data, err := json.Marshal(detail)
	require.NoError(t, err)
	return parseSandbox(data)
}

func TestParseSandbox_readsTheWakeFields(t *testing.T) {
	// Given a read of a sandbox whose start waits for capacity.
	observation, err := parseWakeDetail(t, map[string]any{
		"status": "stopped", "version": 7, "start_pending": true, "last_error": "QUEUE_TIMEOUT",
		"start_timeout_at": wakeDeadline,
	})
	// Then
	require.NoError(t, err)
	info := observation.info
	require.True(t, info.StartPending)
	require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
	require.Equal(t, "QUEUE_TIMEOUT", info.RawLastError)
	require.Equal(t, wakeDeadline, info.StartTimeoutAt.Format(time.RFC3339))
	require.Equal(t, int64(7), observation.wake.version)
	require.True(t, observation.wake.versionKnown)
}

func TestParseSandbox_whenTheWakeFieldsVary(t *testing.T) {
	for name, test := range map[string]struct {
		fields  map[string]any
		want    SandboxLastError
		raw     string
		invalid bool
	}{
		"absent":           {map[string]any{}, "", "", false},
		"null last error":  {map[string]any{"last_error": nil}, "", "", false},
		"future reason":    {map[string]any{"last_error": "LATER"}, SandboxLastErrorUnknown, "LATER", false},
		"mistyped pending": {map[string]any{"start_pending": "yes"}, "", "", true},
		"mistyped version": {map[string]any{"version": "7"}, "", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			observation, err := parseWakeDetail(t, test.fields)
			if test.invalid {
				require.ErrorIs(t, err, ErrBadRequest)
				return
			}
			require.NoError(t, err)
			require.Equal(t, test.want, observation.info.LastError)
			require.Equal(t, test.raw, observation.info.RawLastError)
			require.False(t, observation.info.StartPending)
			require.False(t, observation.wake.versionKnown)
		})
	}
}

func TestMergeBatchItem_takesTheWakeOnlyFromAServerThatReportsIt(t *testing.T) {
	current := SandboxInfo{
		StartPending: true, LastError: SandboxLastErrorQueueTimeout, RawLastError: "QUEUE_TIMEOUT",
		StartTimeoutAt: time.Unix(100, 0),
	}
	for name, test := range map[string]struct {
		fields map[string]any
		kept   bool
	}{
		"older server":  {map[string]any{"status": "stopped"}, true},
		"wake reported": {map[string]any{"status": "running", "version": 9}, false},
		"pending false": {map[string]any{"status": "running", "start_pending": false}, false},
		"pending stays": {map[string]any{"status": "stopped", "version": 9, "start_pending": true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			item, err := parseWakeDetail(t, test.fields)
			require.NoError(t, err)
			merged := mergeBatchItem(current, item)
			if test.kept {
				require.Equal(t, current.StartPending, merged.StartPending)
				require.Equal(t, current.LastError, merged.LastError)
				require.Equal(t, current.StartTimeoutAt, merged.StartTimeoutAt)
				return
			}
			require.Equal(t, item.info.StartPending, merged.StartPending)
			require.Empty(t, merged.LastError)
			require.Empty(t, merged.RawLastError)
			require.True(t, merged.StartTimeoutAt.IsZero())
		})
	}
}

func TestFrameWake_carriesTheFramesWakeFields(t *testing.T) {
	pending := false
	wake := frameWake(events.Update{Version: 12, Wake: events.Wake{
		StartPending: &pending, LastError: "QUEUE_TIMEOUT", LastErrorSent: true, Cause: "start_timed_out",
	}})
	require.Equal(t, wakeObservation{
		version: 12, versionKnown: true, startPending: &pending,
		lastError: "QUEUE_TIMEOUT", lastErrorSent: true, cause: "start_timed_out",
	}, wake)
}

func TestObserveWakeFrame_updatesTheHandle(t *testing.T) {
	pending, settled := true, false
	info := SandboxInfo{StartTimeoutAt: time.Unix(100, 0), LastError: SandboxLastErrorQueueTimeout, RawLastError: "QUEUE_TIMEOUT"}
	// A frame without the fields changes nothing.
	observeWakeFrame(&info, stateObservation{})
	require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
	// A pending frame with last_error null clears the error.
	observeWakeFrame(&info, stateObservation{Wake: wakeObservation{startPending: &pending, lastErrorSent: true}})
	require.True(t, info.StartPending)
	require.Empty(t, info.LastError)
	require.Empty(t, info.RawLastError)
	require.False(t, info.StartTimeoutAt.IsZero())
	// A settled frame clears the deadline.
	observeWakeFrame(&info, stateObservation{Wake: wakeObservation{startPending: &settled}})
	require.False(t, info.StartPending)
	require.True(t, info.StartTimeoutAt.IsZero())
}
