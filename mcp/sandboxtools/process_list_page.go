// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"time"
	"unicode/utf8"
)

type processListEntry struct {
	ProcessID string     `json:"process_id"`
	Command   string     `json:"command"`
	Status    string     `json:"status"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	Name      string     `json:"name,omitempty"`
	createdAt time.Time
}

type processListOutput struct {
	Processes  []processListEntry `json:"processes"`
	NextCursor string             `json:"next_cursor,omitempty"`
	Incomplete bool               `json:"incomplete,omitempty"`
	Note       string             `json:"note,omitempty"`
}

type processListCursor struct {
	Version   int       `json:"v"`
	CreatedAt time.Time `json:"t"`
	ID        string    `json:"id"`
}

func decodeProcessListCursor(value string) (processListCursor, error) {
	var cursor processListCursor
	if value == "" {
		return cursor, nil
	}
	if len(value) <= 1024 {
		data, err := base64.RawURLEncoding.DecodeString(value)
		if err == nil && json.Unmarshal(data, &cursor) == nil &&
			cursor.Version == 1 && !cursor.CreatedAt.IsZero() && processRecordIDValid(cursor.ID) {
			return cursor, nil
		}
	}
	return processListCursor{}, &localError{"BAD_REQUEST", "invalid process list cursor; omit it to start again"}
}

func compareProcessListEntries(a, b processListEntry) int {
	return cmp.Or(b.createdAt.Compare(a.createdAt), cmp.Compare(b.ProcessID, a.ProcessID))
}

func fitProcessList(page []processListEntry, limit int, incomplete bool) (processListOutput, error) {
	output := processListOutput{Processes: page[:min(len(page), limit)], Incomplete: incomplete}
	if incomplete {
		output.Note = processListIncompleteNote
	}
	for {
		if len(output.Processes) > 0 && (len(output.Processes) < len(page) || incomplete) {
			last := output.Processes[len(output.Processes)-1]
			raw, err := json.Marshal(processListCursor{Version: 1, CreatedAt: last.createdAt, ID: last.ProcessID})
			if err != nil {
				return processListOutput{}, err
			}
			output.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		data, err := compactJSON(output)
		if err != nil {
			return processListOutput{}, err
		}
		if utf8.RuneCount(data) <= jsonBudget {
			return output, nil
		}
		if len(output.Processes) == 0 {
			return output, nil
		}
		output.Processes = output.Processes[:len(output.Processes)-1]
	}
}
