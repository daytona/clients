// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// createExec starts the process and holds for at most one round of wait;
// execProcess waits out the rest in /wait rounds.
func (c *call) createExec(
	ctx context.Context, request execCreate, output *processOutput, wait *processWait,
) (record processRecord, resultErr error) {
	body, err := json.Marshal(request)
	if err != nil {
		return processRecord{}, fmt.Errorf("encode process create: %w", err)
	}
	// The command's wait counts from when the create is sent: a Daemon that
	// first waits for a starting or waking sandbox sends what is left of it.
	query := func(sent bool) url.Values {
		return url.Values{
			"waitMs": {strconv.FormatInt(wait.holdMilliseconds(ctx, sent), 10)},
			"logs":   {"base64"},
		}
	}
	resp, err := c.do(ctx, requestSpec{
		Method: http.MethodPost, Path: "/processes", Body: bytes.NewReader(body),
		ContentType: "application/json", Limit: min(12<<20, output.parseCeiling()-output.parsedBytes),
		Query: query(false), QueryAtSend: func() url.Values { return query(true) },
	})
	if err != nil {
		return processRecord{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
	record, err = scanProcessRecord(scanner, output.scanPage)
	if err == nil {
		err = scanner.finish()
	}
	// The inline page counts against the call's parse budget like any page,
	// before a lookup below takes what is left of it.
	output.parsedBytes += scanner.offset
	if output.stopped && (errors.Is(err, errOutputStop) || errors.Is(err, ErrBodyLimit)) {
		if processRecordIDValid(record.ID) {
			return record, nil
		}
		return c.findExec(ctx, request.Name, output)
	}
	if err != nil {
		return processRecord{}, fmt.Errorf("read process create: %w", err)
	}
	return record, nil
}

// findExec finds the process a create made, within what is left of output's
// parse budget, which the lookup is charged to.
func (c *call) findExec(
	ctx context.Context, name string, output *processOutput,
) (match processRecord, resultErr error) {
	limit := min(fileLimit, logParseLimit-output.parsedBytes)
	if limit <= 0 {
		return processRecord{}, recordOverBudget()
	}
	resp, err := c.do(ctx, requestSpec{
		Path: "/processes", Query: url.Values{"name": {name}}, Limit: limit,
	})
	if err != nil {
		return processRecord{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
	defer func() { output.parsedBytes += scanner.offset }()
	err = scanProcessList(scanner, func(record processRecord) error {
		if record.Name != name {
			return nil
		}
		if match.ID != "" {
			return &localError{"INVALID_RESPONSE", "multiple processes matched the command's unique name"}
		}
		match = record
		return nil
	})
	if err == nil {
		err = scanner.finish()
	}
	if err != nil {
		return processRecord{}, fmt.Errorf("find created process: %w", err)
	}
	if match.ID == "" {
		return processRecord{}, &localError{
			"INVALID_RESPONSE",
			"the created process could not be found; use sandbox_process_list before starting it again",
		}
	}
	return match, nil
}
