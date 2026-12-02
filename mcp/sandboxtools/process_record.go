// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
	"time"
)

const processMemberLimit = 64 << 10

type processRecord struct {
	ID                   string
	Name                 string
	Kind                 string
	State                string
	Reason               string
	SessionID            string
	PID                  *int
	ExitCode             *int
	CreatedAt            time.Time
	StartedAt            *time.Time
	ExitedAt             *time.Time
	LastCursor           string
	FirstAvailableCursor string
	Command              string
	TruncatedHead        bool
}

// processRecordLimit bounds one process record's response.
const processRecordLimit = 8 << 20

func (c *call) getProcess(ctx context.Context, id string) (processRecord, error) {
	record, _, err := c.readProcess(ctx, id, processRecordLimit)
	return record, err
}

// readProcess is getProcess within limit bytes, at most processRecordLimit,
// that also reports the bytes of JSON it parsed. A record larger than limit
// is refused.
func (c *call) readProcess(
	ctx context.Context, id string, limit int64,
) (record processRecord, parsed int64, resultErr error) {
	if !processRecordIDValid(id) {
		return record, 0, &localError{"BAD_REQUEST", "process_id must be a safe process identifier"}
	}
	if limit <= 0 {
		return record, 0, recordOverBudget()
	}
	resp, err := c.do(ctx, requestSpec{Path: "/processes/" + id, Limit: min(limit, processRecordLimit)})
	if err != nil {
		return record, 0, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
	defer func() { parsed = scanner.offset }()
	record, err = scanProcessRecord(scanner, nil)
	if err == nil {
		err = scanner.finish()
	}
	if errors.Is(err, ErrBodyLimit) && limit < processRecordLimit {
		return record, 0, recordOverBudget()
	}
	return record, 0, err
}

// errRecordBudget refuses a daemon answer that does not fit in what is left of
// the call's parse budget.
var errRecordBudget = &localError{"PAYLOAD_TOO_LARGE", "the daemon's answers exceed what one call reads"}

func recordOverBudget() error { return errRecordBudget }

func processStatus(p processRecord) string {
	switch p.State {
	case "starting", "provisioning":
		return "starting"
	case "running":
		return "running"
	case "terminal":
		switch p.Reason {
		case "exited", "signaled", "timed_out", "lost", "failed":
			return p.Reason
		default:
			return ""
		}
	default:
		return ""
	}
}

func validateProcessRecord(p processRecord) error {
	if !processRecordIDValid(p.ID) || p.CreatedAt.IsZero() || processStatus(p) == "" {
		return &localError{"INVALID_RESPONSE", "process record has an invalid id, timestamp or status"}
	}
	switch p.Kind {
	case "exec", "pty", "code", "session":
	default:
		return &localError{"INVALID_RESPONSE", "process record has an unknown kind"}
	}
	switch p.Reason {
	case "", "exited", "signaled", "timed_out", "lost", "failed":
	default:
		return &localError{"INVALID_RESPONSE", "process record has an unknown reason"}
	}
	if (p.Name != "" && !processRecordIDValid(p.Name)) ||
		(p.SessionID != "" && !processRecordIDValid(p.SessionID)) {
		return &localError{"INVALID_RESPONSE", "process record has an invalid name or session id"}
	}
	if !processRecordIntValid(p.PID) || !processRecordIntValid(p.ExitCode) {
		return &localError{"INVALID_RESPONSE", "process record has an invalid pid or exit code"}
	}
	return nil
}

func processRecordIntValid(value *int) bool {
	return value == nil || (*value >= -1<<31 && *value <= 1<<31-1)
}

func processRecordIDValid(id string) bool {
	if len(id) == 0 || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	for _, ch := range id {
		if (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') &&
			ch != '-' && ch != '_' && ch != '.' {
			return false
		}
	}
	return true
}
