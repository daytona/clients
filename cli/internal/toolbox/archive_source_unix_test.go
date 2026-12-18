// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package toolbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestArchiveDirectory_refusesAnEntryReplacedByAFIFO_withoutBlocking(t *testing.T) {
	dir, _ := archiveFixture(t)

	_, err := archiveWithSwap(t, dir, "kept.txt", func(current string) error {
		if err := os.Remove(current); err != nil {
			return err
		}
		return unix.Mkfifo(current, 0o644)
	})

	require.ErrorContains(t, err, filepath.Join(dir, "sub", "kept.txt")+" changed while the directory was being archived")
}
