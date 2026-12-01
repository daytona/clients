// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestFreshLogFollowCursorResumesWithoutSkippingFrames(t *testing.T) {
	for _, output := range []string{"", "output"} {
		t.Run(output, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			id := d.PutProcess(sandboxtest.Process{})
			if output != "" {
				d.AppendLog(id, sandboxtest.LogFrame{Data: []byte(output)})
			}
			d.FinishProcess(id, sandboxtest.ExitResult{})
			// When
			response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?follow=true", nil))
			// Then
			var initial struct {
				Cursor string `json:"cursor"`
			}
			_, data, found := strings.Cut(string(response.body), "event: state\ndata: ")
			require.True(t, found)
			line, _, _ := strings.Cut(data, "\n")
			require.NoError(t, json.Unmarshal([]byte(line), &initial))
			require.NotEmpty(t, initial.Cursor)
			resumed := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs?cursor="+url.QueryEscape(initial.Cursor), nil))
			require.Equal(t, 200, resumed.status)
			var page logsPage
			require.NoError(t, json.Unmarshal(resumed.body, &page))
			require.True(t, page.EOF)
			require.NotEmpty(t, page.NextCursor)
			if output == "" {
				require.Empty(t, page.Frames)
			} else {
				require.Len(t, page.Frames, 1)
				require.Equal(t, output, page.Frames[0].Data)
			}
		})
	}
}
