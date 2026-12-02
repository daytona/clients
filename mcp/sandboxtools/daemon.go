// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

type call struct {
	state     *State
	env       Env
	progress  ProgressFunc
	delivered bool
}

type requestSpec struct {
	Method      string
	Path        string
	Query       url.Values
	Body        io.Reader
	ContentType string
	Limit       int64
	Quiet       bool
	// QueryAtSend recomputes Query when the request is sent (DoOptions).
	QueryAtSend func() url.Values
}

func (c *call) do(ctx context.Context, spec requestSpec) (*http.Response, error) {
	method := spec.Method
	if method == "" {
		method = http.MethodGet
	}
	target := &url.URL{Path: spec.Path, RawQuery: spec.Query.Encode()}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), spec.Body)
	if err != nil {
		return nil, fmt.Errorf("build daemon request: %w", err)
	}
	if spec.ContentType != "" {
		req.Header.Set("Content-Type", spec.ContentType)
	}
	limit := spec.Limit
	if limit == 0 {
		limit = jsonLimit
	}
	resp, err := c.env.Daemon.Do(ctx, req, limit, DoOptions{Quiet: spec.Quiet, QueryAtSend: spec.QueryAtSend})
	if method != http.MethodGet && method != http.MethodHead {
		var outcome *OutcomeError
		if !errors.As(err, &outcome) || outcome.Delivery != NotDelivered {
			c.delivered = true
		}
	}
	if err != nil {
		return nil, fmt.Errorf("daemon request: %w", err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	failure := readDaemonError(resp)
	return nil, errors.Join(failure, resp.Body.Close())
}

// LimitBody bounds bytes returned to a reader, reporting ErrBodyLimit when an
// additional byte exists. It preserves Close and never allocates the body.
func LimitBody(body io.ReadCloser, limit int64) io.ReadCloser {
	return &limitedBody{body: body, remaining: max(0, limit)}
}

type limitedBody struct {
	body      io.ReadCloser
	remaining int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining == 0 {
		var probe [1]byte
		n, err := b.body.Read(probe[:])
		if n > 0 {
			return 0, ErrBodyLimit
		}
		return 0, err
	}
	n, err := b.body.Read(p[:min(int64(len(p)), b.remaining)])
	b.remaining -= int64(n)
	return n, err
}

func (b *limitedBody) Close() error { return b.body.Close() }
