// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package dockerignore

import (
	"os"
	"syscall"
)

func readFileIdentity(path string, follow bool) (fileIdentity, bool) {
	stat := os.Stat
	if !follow {
		stat = os.Lstat
	}
	info, err := stat(path)
	if err != nil {
		return fileIdentity{}, false
	}
	sys, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileIdentity{}, false
	}
	return unixFileIdentity(uint64(sys.Dev), uint64(sys.Ino)) //nolint:unconvert // the field types differ by platform
}
