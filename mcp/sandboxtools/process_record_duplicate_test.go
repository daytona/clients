// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessList_whenSystemMemberRepeatedRejectsRecord(t *testing.T) {
	// Given
	raw := `{"items":[{` + processRecordTestBase + `,"system":true,"system":false}]}`
	var records []processRecord
	// When
	err := scanProcessList(newJSONScanner(strings.NewReader(raw)), func(record processRecord) error {
		records = append(records, record)
		return nil
	})
	// Then
	require.Error(t, err)
	require.Empty(t, records)
}

func TestProcessRecord_whenMemberRepeatedRejectsRecord(t *testing.T) {
	for _, field := range []string{
		`"id":"other"`, `"kind":"pty"`, `"state":"terminal"`, `"createdAt":"2026-01-02T00:00:00Z"`,
		`"truncatedHead":true`, `"logs":null,"logs":null`, `"future":true,"future":false`,
	} {
		t.Run(field, func(t *testing.T) {
			// Given
			scanner := newJSONScanner(strings.NewReader("{" + processRecordTestBase + "," + field + "}"))
			// When
			_, err := scanProcessRecord(scanner, func(s *jsonScanner) error { return s.skip() })
			// Then
			var local *localError
			require.ErrorAs(t, err, &local)
			require.Equal(t, "INVALID_RESPONSE", local.code)
		})
	}
}
