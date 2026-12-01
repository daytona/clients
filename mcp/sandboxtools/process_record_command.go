// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strings"
	"unicode/utf8"
)

func scanProcessCommand(s *jsonScanner, target **string) error {
	if s.peek() == 'n' {
		*target = nil
		return s.skip()
	}
	value, err := s.stringPrefix(200)
	if err != nil {
		return err
	}
	*target = &value
	return nil
}

func scanProcessArgv(s *jsonScanner, target **string) error {
	if s.peek() == 'n' {
		*target = nil
		return s.skip()
	}
	var joined strings.Builder
	remaining, first := 200, true
	err := s.array(func() error {
		if !first && remaining > 0 {
			joined.WriteByte(' ')
			remaining--
		}
		first = false
		part, scanErr := s.stringPrefix(remaining)
		if scanErr != nil {
			return scanErr
		}
		joined.WriteString(part)
		remaining -= utf8.RuneCountInString(part)
		return nil
	})
	if err != nil {
		return err
	}
	value := joined.String()
	*target = &value
	return nil
}
