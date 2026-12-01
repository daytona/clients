// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestDaemonErrorPreservesTrace_whenHeaderIsOptional(t *testing.T) {
	for _, header := range []string{"", "header-trace"} {
		t.Run(header, func(t *testing.T) {
			// Given
			resp := infoResponse(`{"code":"BAD_REQUEST","trace_id":"body-trace"}`)
			resp.StatusCode = http.StatusBadRequest
			resp.Header = http.Header{"Content-Type": {"application/json"}}
			resp.Header.Set("X-Daytona-Trace-Id", header)
			defer func() { require.NoError(t, resp.Body.Close()) }()
			// When
			err := readDaemonError(resp)
			// Then
			var failure *daemonError
			require.ErrorAs(t, err, &failure)
			want := "body-trace"
			if header != "" {
				want = header
			}
			require.Equal(t, want, failure.TraceID)
		})
	}
}

func TestDaemonErrorUsesStatus_whenSourceIsNotDaemon(t *testing.T) {
	for _, source := range []string{"", "DAYTONA_DAEMON", "DAYTONA_PROXY", "DAYTONA_API"} {
		t.Run(source, func(t *testing.T) {
			// Given
			failure := &daemonError{Status: http.StatusConflict, Code: "PROCESS_START_FAILED", Source: source}
			// When
			result := (&call{}).failure(failure)
			// Then
			want := "CONFLICT"
			if source == "" || source == "DAYTONA_DAEMON" {
				want = "PROCESS_START_FAILED"
			}
			text, ok := result.Tool.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.True(t, strings.HasPrefix(text.Text, want+":"))
			require.Empty(t, result.Code)
		})
	}
}

func TestBinaryFileRejectsTruncation_whenLengthIsDeclared(t *testing.T) {
	// Given
	reader := io.MultiReader(strings.NewReader("\x00binary"), iotest.ErrReader(io.ErrUnexpectedEOF))
	// When
	result := binaryFileResult(&call{}, reader, 10000)
	// Then
	require.Equal(t, "INVALID_RESPONSE", result.Code)
}

type metadataCloseBody struct{ io.Reader }

func (metadataCloseBody) Close() error { return io.ErrUnexpectedEOF }

func TestExecDirectoryIgnoresCloseError_whenCreationIsAcknowledged(t *testing.T) {
	// Given
	c := call{env: Env{Grant: Grant{FS: true}, Daemon: infoDaemon{
		read: func(context.Context, DoOptions) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusCreated, Body: metadataCloseBody{strings.NewReader("")}}, nil
		},
	}}}
	// When
	err := c.createExecDirectory(t.Context(), "/workspace")
	// Then
	require.NoError(t, err)
}
