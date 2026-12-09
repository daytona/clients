// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
)

type readFileInput struct {
	Path   string      `json:"path"`
	Offset wholeNumber `json:"offset"`
	Limit  wholeNumber `json:"limit"`
}

func init() { handlers["sandbox_read_file"] = readFile }

func readFile(ctx context.Context, c *call, raw json.RawMessage) (result Result) {
	input := readFileInput{Offset: 1, Limit: 2000}
	if err := decodeArgs(raw, &input); err != nil {
		return toolError("BAD_REQUEST", "invalid file read arguments")
	}
	name, err := parsePath(input.Path, 4096)
	if err != nil {
		return c.failure(err)
	}
	resolved, err := c.resolvePath(ctx, name)
	if err != nil {
		return c.failure(err)
	}
	resp, err := c.do(ctx, requestSpec{
		Path: "/files/download", Query: url.Values{"path": {resolved}}, Limit: fileLimit,
	})
	if err != nil {
		return c.failure(err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && result.Tool != nil && !result.Tool.IsError {
			result.Release()
			result = c.failure(closeErr)
		}
	}()
	reader := bufio.NewReaderSize(resp.Body, (8<<10)+1)
	probe, err := reader.Peek((8 << 10) + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return c.failure(err)
	}
	sample := probe[:min(len(probe), 8<<10)]
	if media := fileImageType(sample); media != "" {
		image := fileImage{path: resolved, media: media, size: resp.ContentLength, reader: reader}
		return image.result(ctx, c)
	}
	if binarySample(sample, len(probe) <= 8<<10 && errors.Is(err, io.EOF)) {
		return binaryFileResult(c, reader, resp.ContentLength)
	}
	page := textPage{path: resolved, start: int64(input.Offset), end: int64(input.Offset) - 1, os: c.env.OS}
	if readErr := page.read(ctx, reader, input); readErr != nil {
		return c.failure(readErr)
	}
	return page.result()
}

func binaryFileResult(c *call, reader io.Reader, length int64) Result {
	size, err := io.Copy(io.Discard, reader)
	switch {
	case errors.Is(err, ErrBodyLimit):
		return toolError("BINARY_FILE", fmt.Sprintf("binary file; size_bytes: >%d", size))
	case err != nil:
		return c.failure(err)
	case length >= 0 && size != length:
		return c.failure(&localError{"INVALID_RESPONSE", "the binary file body does not match its declared size"})
	default:
		return toolError("BINARY_FILE", fmt.Sprintf("binary file; size_bytes: %d", size))
	}
}
