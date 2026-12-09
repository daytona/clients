// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func fileImageType(sample []byte) string {
	switch {
	case bytes.HasPrefix(sample, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(sample, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(sample, []byte("GIF87a")), bytes.HasPrefix(sample, []byte("GIF89a")):
		return "image/gif"
	case len(sample) >= 12 && string(sample[:4]) == "RIFF" && string(sample[8:12]) == "WEBP":
		return "image/webp"
	default:
		return ""
	}
}

func binarySample(sample []byte, complete bool) bool {
	for i := 0; i < len(sample); {
		if sample[i] == 0 {
			return true
		}
		if !utf8.FullRune(sample[i:]) {
			return complete // Only a sample cut before EOF can split a valid character.
		}
		r, size := utf8.DecodeRune(sample[i:])
		if r == utf8.RuneError && size == 1 {
			return true
		}
		i += size
	}
	return false
}

type fileImage struct {
	path, media string
	size        int64
	reader      io.Reader
}

func (image fileImage) result(ctx context.Context, c *call) Result {
	if image.size > imageLimit {
		return toolError("BINARY_FILE", fmt.Sprintf("image exceeds 5 MiB; size_bytes: %d", image.size))
	}
	release, err := c.state.imageSlot(ctx)
	if err != nil {
		return c.failure(err)
	}
	held := false
	defer func() {
		if !held {
			release()
		}
	}()
	data, err := io.ReadAll(io.LimitReader(image.reader, imageLimit+1))
	if err != nil {
		return c.failure(err)
	}
	if len(data) > imageLimit {
		return toolError("BINARY_FILE", fmt.Sprintf("image exceeds 5 MiB; size_bytes: >%d", imageLimit))
	}
	result := textResult(fmt.Sprintf("path: %s\nmedia_type: %s\nsize_bytes: %d\n", image.path, image.media, len(data)))
	if result.Tool.IsError {
		return result
	}
	result.Tool.Content = append(result.Tool.Content, &mcp.ImageContent{Data: data, MIMEType: image.media})
	held = true
	return result.withRelease(release)
}
