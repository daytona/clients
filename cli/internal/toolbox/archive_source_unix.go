// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package toolbox

import (
	"os"

	"golang.org/x/sys/unix"
)

// openArchiveRegular opens a regular entry of a directory being archived:
// an entry replaced by a symbolic link fails to open, and one replaced by a
// FIFO opens without blocking (the caller then refuses it).
func openArchiveRegular(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}
