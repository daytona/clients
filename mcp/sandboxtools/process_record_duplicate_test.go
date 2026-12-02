// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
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
		`"truncatedHead":true`, `"logs":null,"logs":null`,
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

func TestProcessRecord_whenUnknownMemberRepeatsSkipsIt(t *testing.T) {
	// Given: an extension the module does not read, repeated.
	scanner := newJSONScanner(strings.NewReader("{" + processRecordTestBase + `,"future":true,"future":false}`))
	// When
	_, err := scanProcessRecord(scanner, func(s *jsonScanner) error { return s.skip() })
	// Then
	require.NoError(t, err)
}

// heapProbe serves a document and records the live heap once most of it has
// been read, while the scan that reads it is still running.
type heapProbe struct {
	*strings.Reader
	at    int64
	probe sync.Once
	heap  uint64
}

func (p *heapProbe) Read(b []byte) (int, error) {
	if p.Size()-int64(p.Len()) >= p.at {
		p.probe.Do(func() { p.heap = liveHeap() })
	}
	return p.Reader.Read(b)
}

func liveHeap() uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

func TestProcessRecord_whenUnknownMembersAreManyRetainsNoneOfThem(t *testing.T) {
	// Given: a record with 400,000 members the module does not read.
	var record strings.Builder
	record.WriteString("{" + processRecordTestBase)
	for i := range 400000 {
		fmt.Fprintf(&record, `,"x%d":0`, i)
	}
	record.WriteString("}")
	document := record.String()
	probe := &heapProbe{Reader: strings.NewReader(document), at: int64(len(document)) * 9 / 10}
	before := liveHeap()
	// When
	_, err := scanProcessRecord(newJSONScanner(probe), func(s *jsonScanner) error { return s.skip() })
	// Then: midway through, the scan held far less than one entry per member.
	require.NoError(t, err)
	require.NotZero(t, probe.heap)
	require.Less(t, int64(probe.heap)-int64(before), int64(4<<20), "the scan retained skipped members")
}
