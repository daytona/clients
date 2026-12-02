// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

// waitProcess waits once, leaving the final status decision to a record read.
// A wait's timed_out reason may mean only that its hold expired.
func (c *call) waitProcess(
	ctx context.Context, id string, requested time.Duration,
) (elapsed time.Duration, resultErr error) {
	budget := waitBudget(ctx, requested)
	if budget <= 0 {
		return 0, nil
	}
	started := c.state.now()
	defer func() { elapsed = max(0, c.state.now().Sub(started)) }()
	stopProgress := startProgress(ctx, c.progress)
	defer stopProgress()
	// The wait counts from when it is sent, as a create's does.
	query := func() url.Values {
		return url.Values{"timeoutMs": {strconv.FormatInt(max(1, waitBudget(ctx, requested).Milliseconds()), 10)}}
	}
	resp, err := c.do(ctx, requestSpec{
		Path: "/processes/" + id + "/wait", Query: query(), QueryAtSend: query, Limit: jsonLimit,
	})
	if err != nil {
		return 0, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
	raw, err := scanner.value(jsonLimit)
	if err == nil {
		err = scanner.finish()
	}
	if err != nil {
		return 0, fmt.Errorf("read process wait: %w", err)
	}
	if len(raw) == 0 || raw[0] != '{' {
		return 0, &localError{"INVALID_RESPONSE", "process wait must return an object"}
	}
	var result struct {
		Reason   string `json:"reason"`
		ExitCode *int32 `json:"exitCode"`
		Signal   string `json:"signal"`
	}
	if decodeErr := json.Unmarshal(raw, &result); decodeErr != nil {
		return 0, fmt.Errorf("decode process wait: %w", decodeErr)
	}
	return 0, nil
}
