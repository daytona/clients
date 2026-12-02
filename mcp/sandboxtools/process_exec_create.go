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

func (c *call) createExec(
	ctx context.Context, request execCreate, output *processOutput,
) (record processRecord, resultErr error) {
	body, err := json.Marshal(request)
	if err != nil {
		return processRecord{}, fmt.Errorf("encode process create: %w", err)
	}
	resp, err := c.do(ctx, requestSpec{
		Method: http.MethodPost, Path: "/processes", Body: bytes.NewReader(body),
		ContentType: "application/json", Limit: 12 << 20,
		Query: url.Values{
			"waitMs": {strconv.FormatInt(waitMilliseconds(ctx, request.Wait), 10)},
			"logs":   {"base64"},
		},
	})
	if err != nil {
		return processRecord{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
	// The inline page counts against the call's parse budget like any page.
	defer func() { output.parsedBytes += scanner.offset }()
	record, err = scanProcessRecord(scanner, output.scanPage)
	if output.stopped && (errors.Is(err, errOutputStop) || errors.Is(err, ErrBodyLimit)) {
		if processRecordIDValid(record.ID) {
			return record, nil
		}
		return c.findExec(ctx, request.Name)
	}
	if err == nil {
		err = scanner.finish()
	}
	if err != nil {
		return processRecord{}, fmt.Errorf("read process create: %w", err)
	}
	return record, nil
}

func (c *call) findExec(ctx context.Context, name string) (match processRecord, resultErr error) {
	resp, err := c.do(ctx, requestSpec{
		Path: "/processes", Query: url.Values{"name": {name}}, Limit: fileLimit,
	})
	if err != nil {
		return processRecord{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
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
