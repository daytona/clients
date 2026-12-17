// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/wait"
)

// reachableProbeTimeout bounds one GET /version of WaitReachable.
const reachableProbeTimeout = 10 * time.Second

// reachableSchedule paces WaitReachable's probes: from half a second, backing
// off to five.
var reachableSchedule = []time.Duration{
	500 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second,
}

// WaitReachable asks the toolbox for its version until it answers, within
// timeout: the wait of a sandbox that reboots in place. A probe that fails in
// transit (no response, a probe timeout, HTTP 429 other than LIMIT_EXCEEDED,
// a 5xx other than 501: the rebooting guest) is asked again; any other
// failure is returned at once. A spent timeout is ExitTimeout wrapping the
// last failed probe.
func (c *Client) WaitReachable(ctx context.Context, timeout time.Duration) error {
	var last error
	_, err := wait.UntilBackoff(ctx, timeout, reachableSchedule,
		func(ctx context.Context, remaining time.Duration) (bool, error) {
			probeCtx, cancel := context.WithTimeout(ctx, min(remaining, reachableProbeTimeout))
			defer cancel()
			resp, err := c.do(probeCtx, http.MethodGet, "/version", nil, nil, "", false)
			if err == nil {
				_ = decodeJSON(resp.Body, nil)
				resp.Body.Close()
				return true, nil
			}
			if (probeCtx.Err() != nil && ctx.Err() == nil) || followDropped(err) {
				last = err
				return false, nil
			}
			return false, err
		},
		func(answered bool) (bool, error) { return answered, nil },
		nil,
	)
	if err != nil && last != nil && cerr.ExitCode(err) == cerr.ExitTimeout && !errors.Is(err, last) {
		return cerr.Wrap(cerr.ExitTimeout, last, "timed out after %s waiting for the sandbox's toolbox to answer", timeout).
			WithHint("the sandbox may still be rebooting; check it with `daytona sandbox get`, or wait longer with a larger --timeout")
	}
	return err
}
