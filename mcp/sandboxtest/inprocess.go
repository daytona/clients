// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

// InProcess returns a transport that runs the same HTTP handlers and contract
// checks without sockets. This keeps waits inside a testing/synctest bubble.
// Streaming handlers should use the default HTTP transport instead.
func (d *Daemon) InProcess() sandboxtools.Daemon { return inProcessDaemon{d} }

type inProcessDaemon struct{ daemon *Daemon }

func (d inProcessDaemon) QuietReads() bool { return d.daemon.QuietReads() }

// The four arguments implement the shared sandboxtools.Daemon interface.
func (d inProcessDaemon) Do(
	ctx context.Context, req *http.Request, limit int64, opts sandboxtools.DoOptions,
) (response *http.Response, resultErr error) {
	attempt, err := d.daemon.prepareRequest(ctx, req, limit, opts)
	if err != nil {
		return nil, err
	}
	// net/http's server normalizes bodyless client requests to a readable EOF.
	if attempt.Body == nil {
		attempt.Body = http.NoBody
	}
	defer func() { resultErr = errors.Join(resultErr, attempt.Body.Close()) }()
	recorder := httptest.NewRecorder()
	d.daemon.serveHTTP(recorder, attempt)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	resp := recorder.Result()
	resp.Body = sandboxtools.LimitBody(resp.Body, limit)
	return resp, nil
}
