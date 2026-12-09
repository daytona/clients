// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestToolDeadlineIncludesTimeSpentAuthenticating(t *testing.T) {
	for _, progress := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "extended"}[progress], func(t *testing.T) {
			// Given: authentication consumed thirty seconds of the request budget.
			received := time.Now().Add(-30 * time.Second)
			observer := &callObserver{
				active: make(map[[32]byte]int), metrics: newMetrics(), now: time.Now,
				logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
			}
			var got time.Time
			handler := observer.middleware(callIdentity{received: received})(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
				got, _ = ctx.Deadline()
				return &mcp.CallToolResult{}, nil
			})
			request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_exec", Arguments: []byte(`{"wait_seconds":60}`)}}
			budget := 45 * time.Second
			if progress {
				request.Params.Meta = mcp.Meta{"progressToken": "progress"}
				budget = 75 * time.Second
			}
			// When.
			_, err := handler(t.Context(), "tools/call", request)
			// Then.
			require.NoError(t, err)
			require.Equal(t, received.Add(budget), got)
		})
	}
}
