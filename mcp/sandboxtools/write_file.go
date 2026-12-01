// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
)

type writeInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type writeOutput struct {
	Path         string `json:"path"`
	BytesWritten int    `json:"bytes_written"`
	Atomic       bool   `json:"atomic"`
	Note         string `json:"note,omitempty"`
}

func init() { handlers["sandbox_write_file"] = writeFile }

func writeFile(ctx context.Context, c *call, raw json.RawMessage) Result {
	var input writeInput
	if err := decodeArgs(raw, &input); err != nil {
		return toolError("BAD_REQUEST", err.Error())
	}
	target, err := parsePath(input.Path, 4096)
	if err != nil {
		return c.failure(err)
	}
	if len(input.Content) > textLimit {
		return toolError("BAD_REQUEST", "content must be UTF-8 text of at most 1 MiB")
	}
	absolute, err := c.resolvePath(ctx, target)
	if err != nil {
		return c.failure(err)
	}
	atomic, err := c.upload(ctx, absolute, []byte(input.Content))
	if err != nil {
		return c.failure(err)
	}
	return structuredResult(writeOutput{
		Path: absolute, BytesWritten: len(input.Content), Atomic: atomic, Note: uploadNote(atomic),
	})
}

func (c *call) upload(ctx context.Context, path string, content []byte) (bool, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "file")
	if err != nil {
		return false, fmt.Errorf("create upload part: %w", err)
	}
	if _, err = part.Write(content); err != nil {
		return false, fmt.Errorf("encode upload: %w", err)
	}
	if err = writer.Close(); err != nil {
		return false, fmt.Errorf("finish upload: %w", err)
	}
	spec := requestSpec{
		Method: http.MethodPost, Path: "/files/upload",
		Query: url.Values{"path": {path}, "atomic": {"true"}},
		Body:  bytes.NewReader(body.Bytes()), ContentType: writer.FormDataContentType(),
	}
	err = c.uploadAttempt(ctx, spec)
	if err == nil {
		return true, nil
	}
	var guest *daemonError
	if !errors.As(err, &guest) || !atomicFallback(guest) {
		return false, err
	}
	spec.Query.Del("atomic")
	spec.Body = bytes.NewReader(body.Bytes())
	return false, c.uploadAttempt(ctx, spec)
}

func atomicFallback(err *daemonError) bool {
	return (err.Status == http.StatusConflict && err.Code == "ATOMIC_UPLOAD_UNSUPPORTED") ||
		(err.Status == http.StatusBadRequest && err.Code == "BAD_REQUEST")
}

func (c *call) uploadAttempt(ctx context.Context, spec requestSpec) error {
	resp, err := c.do(ctx, spec)
	if err != nil {
		return err
	}
	//nolint:errcheck // An acknowledged write must not become a failed edit because response cleanup failed.
	defer resp.Body.Close()
	// Success acknowledges the write. The route declares no body; do not
	// turn an acknowledged mutation into an error by reading unsolicited data.
	return nil
}

func uploadNote(atomic bool) string {
	if atomic {
		return ""
	}
	return "Atomic replacement was unavailable; wrote the content in place."
}
