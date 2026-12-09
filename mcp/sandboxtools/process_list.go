// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

func init() { handlers["sandbox_process_list"] = listProcesses }

const processListIncompleteNote = "The process list was cut short; newer processes may be missing. " +
	"Use sandbox_process_logs for any process whose ID you have."

type processListInput struct {
	State  string      `json:"state"`
	Limit  wholeNumber `json:"limit"`
	Cursor string      `json:"cursor"`
}

func listProcesses(ctx context.Context, c *call, raw json.RawMessage) (result Result) {
	defer func() { result = c.processResult(ctx, result) }()
	input := processListInput{State: "all", Limit: 20}
	if err := decodeArgs(raw, &input); err != nil {
		return c.failure(err)
	}
	cursor, err := decodeProcessListCursor(input.Cursor)
	if err != nil {
		return c.failure(err)
	}
	page, incomplete, err := c.processListPage(ctx, input, cursor)
	if err != nil {
		return c.failure(err)
	}
	output, err := fitProcessList(page, int(input.Limit), incomplete)
	if err != nil {
		return c.failure(err)
	}
	return structuredResult(output)
}

func scanProcessList(s *jsonScanner, visit func(processRecord) error) error {
	found := false
	err := s.object(func(key string) error {
		if key != "items" {
			_, err := s.value(processMemberLimit)
			return err
		}
		if found {
			return &localError{"INVALID_RESPONSE", "process list repeats its items"}
		}
		found = true
		return s.array(func() error {
			var record processRecordScanner
			if err := record.scan(s, nil); err != nil {
				return err
			}
			if record.system {
				return nil
			}
			return visit(record.record)
		})
	})
	if err != nil {
		return fmt.Errorf("process list: %w", err)
	}
	if !found {
		return &localError{"INVALID_RESPONSE", "process list is missing its items"}
	}
	return s.finish()
}

func (c *call) processListPage(ctx context.Context, input processListInput,
	cursor processListCursor,
) (page []processListEntry, incomplete bool, resultErr error) {
	resp, err := c.do(ctx, requestSpec{Path: "/processes", Limit: fileLimit})
	if err != nil {
		return nil, false, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	page = make([]processListEntry, 0, input.Limit+1)
	after := processListEntry{ProcessID: cursor.ID, createdAt: cursor.CreatedAt}
	err = scanProcessList(newJSONScanner(resp.Body), func(p processRecord) error {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		if input.State == "running" && p.State == "terminal" {
			return nil
		}
		entry := processListEntry{
			ProcessID: p.ID, Command: p.Command, Status: processStatus(p), ExitCode: p.ExitCode,
			StartedAt: p.StartedAt, Name: p.Name, createdAt: p.CreatedAt,
		}
		if cursor.ID != "" && compareProcessListEntries(entry, after) <= 0 {
			return nil
		}
		index, _ := slices.BinarySearchFunc(page, entry, compareProcessListEntries)
		if index < int(input.Limit)+1 {
			if len(page) == int(input.Limit)+1 {
				page = page[:len(page)-1]
			}
			page = slices.Insert(page, index, entry)
		}
		return nil
	})
	if errors.Is(err, ErrBodyLimit) || errors.Is(err, context.DeadlineExceeded) {
		return page, true, nil
	}
	return page, false, err
}
