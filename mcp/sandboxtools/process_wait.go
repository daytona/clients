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

// waitProcess waits for the process to end, at most requested and within the
// call's deadline, leaving the final status decision to a record read. With
// output, the waits count against its parse budget (waitRounds).
func (c *call) waitProcess(
	ctx context.Context, id string, requested time.Duration, output *processOutput,
) (elapsed time.Duration, resultErr error) {
	wait := &processWait{requested: requested}
	if wait.remaining(ctx) <= 0 {
		return 0, nil
	}
	started := c.state.now()
	defer func() { elapsed = max(0, c.state.now().Sub(started)) }()
	stopProgress := startProgress(ctx, c.progress)
	defer stopProgress()
	return 0, c.waitRounds(ctx, id, wait, output)
}

// waitRounds waits out what is left of wait in /wait rounds of at most
// waitRound, until the process ends or the wait is spent. With output, each
// answer is read within, and counts against, its parse budget, and waiting
// stops once too little is left, so the output read keeps the rest.
func (c *call) waitRounds(ctx context.Context, id string, wait *processWait, output *processOutput) error {
	for wait.remaining(ctx) > 0 {
		if output != nil && output.parseCeiling()-output.parsedBytes < logPageFloor {
			return nil
		}
		ended, err := c.waitRoundOnce(ctx, id, wait, output)
		if err != nil || ended {
			return err
		}
	}
	return nil
}

// waitRoundOnce sends one /wait round and reports whether the process ended.
// A timed_out reason may mean only that the round's hold expired: one with an
// exit code or a signal, or answered before the hold ended, means the process
// ended at its own time limit.
func (c *call) waitRoundOnce(
	ctx context.Context, id string, wait *processWait, output *processOutput,
) (ended bool, resultErr error) {
	// The round counts from when it is sent, as a create's wait does.
	query := func(sent bool) url.Values {
		return url.Values{"timeoutMs": {strconv.FormatInt(wait.holdMilliseconds(ctx, sent), 10)}}
	}
	limit := int64(jsonLimit)
	if output != nil {
		limit = min(limit, output.parseCeiling()-output.parsedBytes)
	}
	resp, err := c.do(ctx, requestSpec{
		Path: "/processes/" + id + "/wait", Query: query(false),
		QueryAtSend: func() url.Values { return query(true) }, Limit: limit,
	})
	if err != nil {
		return false, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
	if output != nil {
		defer func() { output.parsedBytes += scanner.offset }()
	}
	raw, err := scanner.value(jsonLimit)
	if err == nil {
		err = scanner.finish()
	}
	if err != nil {
		if output != nil && errors.Is(err, ErrBodyLimit) {
			// The answer is larger than what is left of the budget: stop
			// waiting, and leave the rest of the budget to the output.
			return true, nil
		}
		return false, fmt.Errorf("read process wait: %w", err)
	}
	if len(raw) == 0 || raw[0] != '{' {
		return false, &localError{"INVALID_RESPONSE", "process wait must return an object"}
	}
	var result struct {
		Reason   string `json:"reason"`
		ExitCode *int32 `json:"exitCode"`
		Signal   string `json:"signal"`
	}
	if decodeErr := json.Unmarshal(raw, &result); decodeErr != nil {
		return false, fmt.Errorf("decode process wait: %w", decodeErr)
	}
	return result.Reason != "timed_out" || result.ExitCode != nil || result.Signal != "" || wait.answeredEarly(), nil
}
