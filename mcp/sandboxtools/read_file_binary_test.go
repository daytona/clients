// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestReadFileRejectsBinaryBySample(t *testing.T) {
	for _, data := range [][]byte{
		{0, 'a'},
		{0xff, 'a'},
		{0xe0, 0x80, 0x80},
		{0xe2, 0x82},
		{'a', 0xf0},
		{'a', 0},
		append([]byte("GIF88a"), 0), append([]byte("RIFF1234WAVE"), 0),
	} {
		t.Run(strconv.Itoa(len(data))+"-"+strconv.Itoa(int(data[0])), func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/not-an-image.png", data)
			// When
			result := runFileRead(t, daemon, readFileRequest{Path: "/not-an-image.png"})
			// Then
			require.True(t, result.Tool.IsError)
			require.Equal(t, "BINARY_FILE", result.Code)
			require.Contains(t, fileResultText(t, result), "size_bytes: "+strconv.Itoa(len(data)))
			require.Len(t, result.Tool.Content, 1)
		})
	}
}

func TestReadFileCountsUnknownBinarySize(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.Handle("GET /files/download", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		if _, err := w.Write(bytes.Repeat([]byte{0}, 9000)); err != nil {
			return
		}
	})
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/binary"})
	// Then
	require.Equal(t, "BINARY_FILE", result.Code)
	require.Contains(t, fileResultText(t, result), "size_bytes: 9000")
}

func TestReadFileRejectsTruncatedBinary_whenDeclaredSizeExceedsBody(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.Handle("GET /files/download", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10000")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(make([]byte, 9000)); err != nil {
			return
		}
	})
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/binary"})
	// Then
	require.Equal(t, "INVALID_RESPONSE", result.Code)
}

func TestReadFileBoundsUnknownBinarySize(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.Handle("GET /files/download", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		if _, err := io.CopyN(w, repeatedFileByte(0), 65<<20); err != nil {
			return
		}
	})
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/binary"})
	// Then
	require.Equal(t, "BINARY_FILE", result.Code)
	require.Contains(t, fileResultText(t, result), "size_bytes: >67108864")
}

func TestReadFileRecognizesImageMagicRatherThanName(t *testing.T) {
	for _, tc := range []struct {
		name, media, magic string
	}{
		{"png", "image/png", "\x89PNG\r\n\x1a\n"},
		{"jpeg", "image/jpeg", "\xff\xd8\xff"},
		{"gif87", "image/gif", "GIF87a"},
		{"gif89", "image/gif", "GIF89a"},
		{"webp", "image/webp", "RIFF1234WEBP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			data := []byte(tc.magic + "\x00payload")
			daemon.PutFile("/image.txt", data)
			// When
			result := runFileRead(t, daemon, readFileRequest{Path: "/image.txt"})
			// Then
			require.False(t, result.Tool.IsError)
			require.Nil(t, result.Tool.StructuredContent)
			require.Len(t, result.Tool.Content, 2)
			image, ok := result.Tool.Content[1].(*mcp.ImageContent)
			require.True(t, ok)
			require.Equal(t, tc.media, image.MIMEType)
			require.Equal(t, data, image.Data)
			header := fileResultText(t, result)
			require.Contains(t, header, "path: /image.txt\n")
			require.Contains(t, header, "media_type: "+tc.media+"\n")
			require.Contains(t, header, "size_bytes: "+strconv.Itoa(len(data))+"\n")
		})
	}
}

func TestReadFileImageByteLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    int
		chunked bool
	}{
		{"at limit", 5 << 20, false},
		{"declared oversized", (5 << 20) + 1, false},
		{"streamed oversized", (5 << 20) + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			data := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("a", tc.size-8))
			daemon.Handle("GET /files/download", func(w http.ResponseWriter, r *http.Request) {
				if !tc.chunked {
					w.Header().Set("Content-Length", strconv.Itoa(tc.size))
				}
				w.WriteHeader(http.StatusOK)
				if tc.chunked {
					if err := http.NewResponseController(w).Flush(); err != nil {
						return
					}
				}
				if _, err := w.Write(data); err != nil {
					return
				}
			})
			// When
			result := runFileRead(t, daemon, readFileRequest{Path: "/image"})
			// Then
			if tc.size > 5<<20 {
				require.Equal(t, "BINARY_FILE", result.Code)
				require.True(t, result.Tool.IsError)
				require.Len(t, result.Tool.Content, 1)
			} else {
				require.False(t, result.Tool.IsError)
				require.Len(t, result.Tool.Content, 2)
				image, ok := result.Tool.Content[1].(*mcp.ImageContent)
				require.True(t, ok)
				require.Equal(t, data, image.Data)
			}
		})
	}
}
