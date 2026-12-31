// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build windows

package dockerignore

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// RealPath returns path with every link in it resolved. filepath.EvalSymlinks leaves directory
// junctions (mount points) in place, while opening a path through one reads its target, so the
// path the system opens is asked for instead.
func RealPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	name, err := windows.UTF16PtrFromString(toExtendedLengthPath(absolute))
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	buffer := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", err
		}
		if int(n) < len(buffer) {
			return filepath.Clean(trimExtendedPrefix(windows.UTF16ToString(buffer[:n]))), nil
		}
		buffer = make([]uint16, n)
	}
}

// trimExtendedPrefix turns `\\?\C:\x` into `C:\x` and `\\?\UNC\server\share` into
// `\\server\share`, the forms filepath.Abs returns.
func trimExtendedPrefix(path string) string {
	switch {
	case strings.HasPrefix(path, `\\?\UNC\`):
		return `\\` + path[len(`\\?\UNC\`):]
	case strings.HasPrefix(path, `\\?\`):
		return path[len(`\\?\`):]
	}
	return path
}
