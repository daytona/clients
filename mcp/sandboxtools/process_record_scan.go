// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"fmt"
	"strings"
)

type processRecordScanner struct {
	record        processRecord
	system        bool
	shell         *string
	argv          *string
	code          *string
	truncatedHead *bool
}

func scanProcessRecord(s *jsonScanner, logs func(*jsonScanner) error) (processRecord, error) {
	var record processRecordScanner
	err := record.scan(s, logs)
	return record.record, err
}

// processRecordMembers are the members a record scan reads. A repeat of one is
// refused. Other members are skipped and not remembered, so a hostile record's
// unknown members cost no memory beyond the one being read.
var processRecordMembers = map[string]struct{}{
	"id": {}, "kind": {}, "state": {}, "name": {}, "reason": {}, "sessionId": {},
	"lastCursor": {}, "firstAvailableCursor": {}, "shellCommand": {}, "argv": {},
	"code": {}, "createdAt": {}, "startedAt": {}, "exitedAt": {}, "pid": {},
	"exitCode": {}, "system": {}, "truncatedHead": {}, "logs": {},
}

func (r *processRecordScanner) scan(s *jsonScanner, logs func(*jsonScanner) error) error {
	seen := make(map[string]struct{}, len(processRecordMembers))
	err := s.object(func(key string) error {
		if _, known := processRecordMembers[key]; known {
			if _, duplicate := seen[key]; duplicate {
				return &localError{"INVALID_RESPONSE", "process record repeats a member"}
			}
			seen[key] = struct{}{}
		}
		if key == "logs" && logs != nil {
			if s.peek() == 'n' {
				return s.skip()
			}
			return logs(s)
		}
		return r.member(s, key)
	})
	if err != nil {
		return fmt.Errorf("process record: %w", err)
	}
	if r.truncatedHead == nil {
		return &localError{"INVALID_RESPONSE", "process record is missing truncatedHead"}
	}
	r.record.TruncatedHead = *r.truncatedHead
	switch {
	case r.shell != nil:
		r.record.Command = *r.shell
	case r.argv != nil:
		r.record.Command = *r.argv
	case r.code != nil:
		r.record.Command, _, _ = strings.Cut(*r.code, "\n")
		r.record.Command = strings.TrimSuffix(r.record.Command, "\r")
	}
	return validateProcessRecord(r.record)
}

func (r *processRecordScanner) member(s *jsonScanner, key string) error {
	switch key {
	case "shellCommand":
		return scanProcessCommand(s, &r.shell)
	case "argv":
		return scanProcessArgv(s, &r.argv)
	case "code":
		return scanProcessCommand(s, &r.code)
	case "createdAt":
		return scanProcessMember(s, &r.record.CreatedAt)
	case "startedAt":
		return scanProcessOptionalMember(s, &r.record.StartedAt)
	case "exitedAt":
		return scanProcessOptionalMember(s, &r.record.ExitedAt)
	case "pid":
		return scanProcessOptionalMember(s, &r.record.PID)
	case "exitCode":
		return scanProcessOptionalMember(s, &r.record.ExitCode)
	case "system":
		return scanProcessMember(s, &r.system)
	case "truncatedHead":
		return scanProcessMember(s, &r.truncatedHead)
	default:
		return r.textMember(s, key)
	}
}

func (r *processRecordScanner) textMember(s *jsonScanner, key string) error {
	switch key {
	case "id":
		return scanProcessMember(s, &r.record.ID)
	case "kind":
		return scanProcessMember(s, &r.record.Kind)
	case "state":
		return scanProcessMember(s, &r.record.State)
	case "name":
		return scanProcessOptionalText(s, &r.record.Name)
	case "reason":
		return scanProcessOptionalText(s, &r.record.Reason)
	case "sessionId":
		return scanProcessOptionalText(s, &r.record.SessionID)
	case "lastCursor":
		return scanProcessOptionalText(s, &r.record.LastCursor)
	case "firstAvailableCursor":
		return scanProcessOptionalText(s, &r.record.FirstAvailableCursor)
	default:
		_, err := s.value(processMemberLimit)
		return err
	}
}

// scanProcessMember is the JSON boundary for individual typed record fields.
func scanProcessMember[T any](s *jsonScanner, target *T) error {
	raw, err := s.value(processMemberLimit)
	if err != nil {
		return err
	}
	if string(raw) == "null" {
		return &localError{"INVALID_RESPONSE", "process record has a null member"}
	}
	if decodeErr := json.Unmarshal(raw, target); decodeErr != nil {
		return fmt.Errorf("process member: %w", decodeErr)
	}
	return nil
}

func scanProcessOptionalText(s *jsonScanner, target *string) error {
	if s.peek() == 'n' {
		*target = ""
		return s.skip()
	}
	return scanProcessMember(s, target)
}

func scanProcessOptionalMember[T any](s *jsonScanner, target **T) error {
	if s.peek() == 'n' {
		*target = nil
		return s.skip()
	}
	return scanProcessMember(s, target)
}
