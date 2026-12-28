// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecoderAcceptsContractFramesWhenProtocolAddsUnknownFields(t *testing.T) {
	// Given
	data, err := os.ReadFile("../../../contract/sandbox-events-protocol.json")
	if errors.Is(err, os.ErrNotExist) && os.Getenv("DAYTONA_SDK_GO_REQUIRE_FIXTURES") == "" {
		t.Skip("protocol drift requires the repository's contract fixture")
	}
	require.NoError(t, err)
	var contract struct {
		ServerFrames []struct {
			Name  string          `json:"name"`
			Frame json.RawMessage `json:"frame"`
		} `json:"server_frames"`
	}
	require.NoError(t, json.Unmarshal(data, &contract))
	for _, example := range contract.ServerFrames {
		t.Run(example.Name, func(t *testing.T) {
			// When
			decoded, valid := decodeFrame(example.Frame)

			// Then
			require.True(t, valid)
			switch example.Name {
			case "snapshot", "event", "event_failed":
				require.Equal(t, Wake{}, decoded.Wake)
			case "event_start_timed_out":
				pending := false
				require.Equal(t, Wake{
					StartPending: &pending, LastError: "QUEUE_TIMEOUT", LastErrorSent: true, Cause: "start_timed_out",
				}, decoded.Wake)
				require.Equal(t, "stopped", decoded.Status)
				require.InDelta(t, 12, decoded.Version, 0)
			case "error_not_found", "error_limit", "error_limit_inbound", "error_malformed_frame",
				"error_malformed_id", "ping", "pong":
			default:
				t.Fatalf("contract frame %q is not handled by this test: assert what the decoder makes of it", example.Name)
			}
		})
	}
}

func TestDecodeWake_whenFieldsAreMistypedOrMisplaced_ignoresThem(t *testing.T) {
	pending := true
	for name, test := range map[string]struct {
		data  string
		event bool
		want  Wake
	}{
		"mistyped":           {`{"start_pending":"yes","last_error":5,"cause":7}`, true, Wake{}},
		"null last error":    {`{"last_error":null}`, true, Wake{LastErrorSent: true}},
		"cause on snapshot":  {`{"start_pending":true,"cause":"start_timed_out"}`, false, Wake{StartPending: &pending}},
		"unknown cause kept": {`{"cause":"later"}`, true, Wake{Cause: "later"}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, test.want, decodeWake([]byte(test.data), test.event))
		})
	}
}

func TestPackingRespectsByteAndIDLimitsWhenIDsNeedEscaping(t *testing.T) {
	// Given
	ids := make([]subscription, 2500)
	for i := range ids {
		ids[i] = subscription{ID: strings.Repeat(`"<>&`, 30)}
	}
	for _, kind := range []string{"subscribe", "unsubscribe"} {
		t.Run(kind, func(t *testing.T) {
			// When
			frames, err := subscriptionFrames(kind, ids)

			// Then
			require.NoError(t, err)
			total := 0
			for _, data := range frames {
				require.LessOrEqual(t, len(data), maxClientFrame)
				var f struct {
					IDs []json.RawMessage `json:"ids"`
				}
				require.NoError(t, json.Unmarshal(data, &f))
				require.LessOrEqual(t, len(f.IDs), maxFrameIDs)
				total += len(f.IDs)
			}
			require.Equal(t, len(ids), total)
		})
	}
}

func TestDecoderRejectsOversizedAndDeepFramesWhenParsing(t *testing.T) {
	for name, payload := range map[string]string{
		"oversized utf8": `{"type":"ping","extension":"` + strings.Repeat("界", maxServerFrame/3) + `"}`,
		"too deep":       `{"type":"ping","extension":` + strings.Repeat("[", 600) + "0" + strings.Repeat("]", 600) + "}",
		"invalid utf8":   "{\"type\":\"ping\",\"extension\":\"\xff\"}",
		"unknown type":   `{"type":"future"}`,
	} {
		t.Run(name, func(t *testing.T) {
			// Given / When
			_, valid := decodeFrame([]byte(payload))

			// Then
			require.False(t, valid)
		})
	}
}
