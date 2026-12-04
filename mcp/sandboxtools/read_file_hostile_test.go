// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestReadFileRefusesRedirectWithoutFollowing(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.Handle("GET /files/download", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/unexpected")
		w.WriteHeader(http.StatusFound)
	})
	daemon.Handle("GET /unexpected", func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed guest redirect")
		w.WriteHeader(http.StatusInternalServerError)
	})
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/text"})
	// Then
	require.True(t, result.Tool.IsError)
	require.Equal(t, "INVALID_RESPONSE", result.Code)
	require.Len(t, daemon.Requests(), 1)
}

func TestReadFileRefusesTruncatedHTTPBody(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.Handle("GET /files/download", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "9000")
		if _, err := io.WriteString(w, "incomplete"); err != nil {
			return
		}
	})
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/text"})
	// Then
	require.True(t, result.Tool.IsError)
	require.Equal(t, "INVALID_RESPONSE", result.Code)
}

// Faults wrap the real HTTP-backed daemon only at the body boundary.
type fileReadFaultDaemon struct {
	*sandboxtest.Daemon
	wrap func(io.ReadCloser) io.ReadCloser
}

func (daemon fileReadFaultDaemon) Do(ctx context.Context, req *http.Request, limit int64,
	options sandboxtools.DoOptions,
) (*http.Response, error) {
	response, err := daemon.Daemon.Do(ctx, req, limit, options)
	if err != nil {
		return nil, err
	}
	response.Body = daemon.wrap(response.Body)
	return response, nil
}

type fileReadDeadlineBody struct {
	io.ReadCloser
	remaining int
}

func (body *fileReadDeadlineBody) Read(data []byte) (int, error) {
	if body.remaining == 0 {
		return 0, context.DeadlineExceeded
	}
	n, err := body.ReadCloser.Read(data[:min(len(data), body.remaining)])
	body.remaining -= n
	return n, err
}

func TestReadFileDeadlineDuringLongLineReturnsBoundedPrefix(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/long", []byte(strings.Repeat("x", 50000)))
	fault := fileReadFaultDaemon{Daemon: daemon, wrap: func(body io.ReadCloser) io.ReadCloser {
		return &fileReadDeadlineBody{ReadCloser: body, remaining: 40000}
	}}
	// When
	result := sandboxtools.Run(t.Context(), sandboxtools.NewState(sandboxtools.StateConfig{}),
		sandboxtools.Env{Daemon: fault, Grant: sandboxtools.Grant{FS: true}, OS: sandboxtools.OSWindows},
		"sandbox_read_file", json.RawMessage(`{"path":"/long"}`), nil)
	defer result.Release()
	// Then
	header, body := fileReadText(t, result)
	require.Equal(t, strings.Repeat("x", 36000), body)
	require.Equal(t, "true", header["truncated"])
	require.NotContains(t, header, "next_offset")
	require.Contains(t, header["note"], "Get-Content -Raw")
	require.Contains(t, header["note"], ".Substring")
}

type fileReadCancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	read   int
}

func (body *fileReadCancelBody) Read(data []byte) (int, error) {
	n, err := body.ReadCloser.Read(data)
	body.read += n
	if body.read >= 8192 {
		body.cancel()
	}
	return n, err
}

func TestReadFileImageSlotsRemainHeldUntilTransmission(t *testing.T) {
	// Given — all eight returned images remain in flight.
	daemon := sandboxtest.New(t)
	daemon.PutFile("/image", []byte("\x89PNG\r\n\x1a\n"+strings.Repeat("x", 8184)))
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	env := sandboxtools.Env{Daemon: daemon, Grant: sandboxtools.Grant{FS: true}}
	args := json.RawMessage(`{"path":"/image"}`)
	results := make([]sandboxtools.Result, 8)
	for i := range results {
		results[i] = sandboxtools.Run(t.Context(), state, env, "sandbox_read_file", args, nil)
		t.Cleanup(results[i].Release)
		require.False(t, results[i].Tool.IsError)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	env.Daemon = fileReadFaultDaemon{Daemon: daemon, wrap: func(body io.ReadCloser) io.ReadCloser {
		return &fileReadCancelBody{ReadCloser: body, cancel: cancel}
	}}
	// When — the ninth call runs out of time after detecting the image.
	result := sandboxtools.Run(ctx, state, env, "sandbox_read_file", args, nil)
	defer result.Release()
	// Then
	require.Equal(t, "SERVICE_UNAVAILABLE", result.Code)
	require.True(t, result.Tool.IsError)
}

func TestReadFileImageReleaseIsIdempotentAndReturnsSlot(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/image", []byte("\x89PNG\r\n\x1a\n"))
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	env := sandboxtools.Env{Daemon: daemon, Grant: sandboxtools.Grant{FS: true}}
	args := json.RawMessage(`{"path":"/image"}`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	results := make([]sandboxtools.Result, 8)
	for i := range results {
		results[i] = sandboxtools.Run(t.Context(), state, env, "sandbox_read_file", args, nil)
		t.Cleanup(results[i].Release)
		require.False(t, results[i].Tool.IsError)
	}
	results[0].Release()
	results[0].Release()
	// When
	result := sandboxtools.Run(ctx, state, env, "sandbox_read_file", args, nil)
	defer result.Release()
	// Then
	require.False(t, result.Tool.IsError)
	require.IsType(t, &mcp.ImageContent{}, result.Tool.Content[1])
}

func TestReadFileFailedImagesImmediatelyReleaseSlots(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/image", []byte("\x89PNG\r\n\x1a\n"+strings.Repeat("x", 16384)))
	fault := fileReadFaultDaemon{Daemon: daemon, wrap: func(body io.ReadCloser) io.ReadCloser {
		return &fileReadDeadlineBody{ReadCloser: body, remaining: 9000}
	}}
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	env := sandboxtools.Env{Daemon: fault, Grant: sandboxtools.Grant{FS: true}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// When — each read fails after acquiring an image slot.
	results := make([]sandboxtools.Result, 9)
	for i := range results {
		results[i] = sandboxtools.Run(ctx, state, env, "sandbox_read_file",
			json.RawMessage(`{"path":"/image"}`), nil)
		t.Cleanup(results[i].Release)
	}
	// Then — the ninth also reaches its body read rather than exhausting slots.
	for _, result := range results {
		require.True(t, result.Tool.IsError)
		require.Equal(t, "REQUEST_TIMEOUT", result.Code)
	}
}

type fileReadCloseFailure struct{ io.ReadCloser }

var errFileReadClose = errors.New("file stream close failed")

func (body fileReadCloseFailure) Close() error {
	return errors.Join(body.ReadCloser.Close(), errFileReadClose)
}

func TestReadFileCloseFailureReleasesSuccessfulImageSlot(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/image", []byte("\x89PNG\r\n\x1a\n"))
	fault := fileReadFaultDaemon{Daemon: daemon, wrap: func(body io.ReadCloser) io.ReadCloser {
		return fileReadCloseFailure{ReadCloser: body}
	}}
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	env := sandboxtools.Env{Daemon: fault, Grant: sandboxtools.Grant{FS: true}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// When
	results := make([]sandboxtools.Result, 9)
	for i := range results {
		results[i] = sandboxtools.Run(ctx, state, env, "sandbox_read_file",
			json.RawMessage(`{"path":"/image"}`), nil)
		t.Cleanup(results[i].Release)
	}
	// Then
	for _, result := range results {
		require.True(t, result.Tool.IsError)
		require.Equal(t, "INVALID_RESPONSE", result.Code)
		require.Len(t, result.Tool.Content, 1)
	}
}
