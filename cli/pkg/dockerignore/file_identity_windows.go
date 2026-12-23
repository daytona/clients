// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build windows

package dockerignore

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func readFileIdentity(path string, follow bool) (fileIdentity, bool) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return fileIdentity{}, false
	}
	name, err := windows.UTF16PtrFromString(toExtendedLengthPath(absolute))
	if err != nil {
		return fileIdentity{}, false
	}
	flags := uint32(windows.FILE_FLAG_BACKUP_SEMANTICS)
	if !follow {
		flags |= windows.FILE_FLAG_OPEN_REPARSE_POINT
	}
	handle, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return fileIdentity{}, false
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return fileIdentity{}, false
	}
	index := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	return windowsFileIdentity(uint64(info.VolumeSerialNumber), 0, index)
}
