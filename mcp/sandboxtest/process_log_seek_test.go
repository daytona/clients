// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLogPage_whenSeekingPreservesSplitTextAcrossChannels(t *testing.T) {
	for _, evicted := range []bool{false, true} {
		t.Run(map[bool]string{false: "retained prefix", true: "evicted prefix"}[evicted], func(t *testing.T) {
			// Given
			d := New(t)
			id := d.PutProcess(Process{})
			first := d.AppendLog(id, LogFrame{Data: []byte{0xf0}})
			d.AppendLog(id, LogFrame{Data: []byte{0x9f}})
			d.AppendLog(id, LogFrame{Data: []byte{0x98}})
			for range 100 {
				d.AppendLog(id, LogFrame{Channel: "stderr", Data: []byte("other")})
				d.AppendLog(id, LogFrame{})
			}
			last := d.AppendLog(id, LogFrame{Channel: "stderr", Data: []byte("last")})
			d.AppendLog(id, LogFrame{Data: []byte{0x80}})
			if evicted {
				d.EvictLogsThrough(id, first)
			}
			// When
			page, err := d.readLogs(id, logOptions{cursor: last, limit: 1, encoding: "text"})
			// Then
			require.Nil(t, err)
			require.Len(t, page.page.Frames, 1)
			want := "😀"
			if evicted {
				want = "�"
			}
			require.Equal(t, want, page.page.Frames[0].Data)
		})
	}
}

func TestLogPage_whenSeekingBase64SkipsEarlierEncodingAllocations(t *testing.T) {
	// Given
	d := New(t)
	id := d.PutProcess(Process{})
	for range 1000 {
		d.AppendLog(id, LogFrame{Data: []byte("previous")})
	}
	d.AppendLog(id, LogFrame{Data: []byte("last")})
	entry := d.processes[id]
	var page logPage
	// When
	allocations := testing.AllocsPerRun(1, func() {
		page = entry.logPage(logOptions{start: 1000, limit: 1, encoding: "base64"})
	})
	// Then
	require.Len(t, page.Frames, 1)
	require.Equal(t, "bGFzdA==", page.Frames[0].Data)
	require.Less(t, allocations, float64(30), "encoding work must depend on page size, not the preceding log")
}
