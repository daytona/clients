// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
)

// Names that are one plain file on POSIX but a path on Windows.
var windowsPathNames = []string{`q3\..\..\.git\hooks\pre-commit`, `C:x.txt`, `x.txt:stream`, `\\host\share\x`, `.. `}

func requireEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing may be written")
}

func TestToolboxCP_downloadIntoDirectoryRefusesDotDotName(t *testing.T) {
	// Given a destination directory
	parent := t.TempDir()
	dest := filepath.Join(parent, "reports")
	require.NoError(t, os.Mkdir(dest, 0o755))

	// When the remote name is `..`
	_, _, err := runToolboxCLI(t, []string{"sandbox", "cp", "sbx:/tmp/..", dest + string(filepath.Separator)}, []toolboxExpectedRequest{
		{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")},
	})

	// Then the copy is refused before anything is signed or written
	require.Error(t, err)
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Contains(t, err.Error(), "not a plain local file name")
	requireEmptyDir(t, dest)
}

func TestToolboxCP_downloadIntoDirectoryRefusesWindowsPathNamesOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows reads these names as paths")
	}
	for _, name := range windowsPathNames {
		t.Run(name, func(t *testing.T) {
			// Given a destination directory
			dest := filepath.Join(t.TempDir(), "reports")
			require.NoError(t, os.Mkdir(dest, 0o755))

			// When a remote name holds a Windows path
			_, _, err := runToolboxCLI(t, []string{"sandbox", "cp", "sbx:/tmp/" + name, dest + `\`}, []toolboxExpectedRequest{
				{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")},
			})

			// Then the copy is refused and nothing is written
			require.Error(t, err)
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			requireEmptyDir(t, dest)
			requireOnlyEntry(t, filepath.Dir(dest), "reports")
		})
	}
}

func TestToolboxCP_recursiveDownloadIntoDirectoryRefusesWindowsPathNamesOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows reads these names as paths")
	}
	for _, name := range windowsPathNames {
		t.Run(name, func(t *testing.T) {
			// Given a destination directory
			dest := filepath.Join(t.TempDir(), "reports")
			require.NoError(t, os.Mkdir(dest, 0o755))

			// When a remote directory name holds a Windows path
			_, _, err := runToolboxCLI(t, []string{"sandbox", "cp", "-r", "sbx:/tmp/" + name, dest + `\`}, []toolboxExpectedRequest{
				{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")},
			})

			// Then the copy is refused before the archive is read
			require.Error(t, err)
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			requireEmptyDir(t, dest)
			requireOnlyEntry(t, filepath.Dir(dest), "reports")
		})
	}
}

func TestToolboxCP_downloadIntoDirectoryKeepsBackslashNamesOnPOSIX(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX reads a backslash as part of the name")
	}
	// Given a destination directory
	dest := t.TempDir()
	name := `q3\..\..\x`

	// When a remote name holds a backslash
	_, _, err := runToolboxCLI(t, []string{"sandbox", "cp", "sbx:/tmp/" + name, dest + "/"}, []toolboxExpectedRequest{
		{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")},
		{method: http.MethodPost, path: "/sandboxes/sbx/files/sign", status: 200, auth: true, response: signedFileURLFixture(t, "GET", "/tmp/"+name), check: expectSignFileRequest("GET", "/tmp/"+name)},
		{method: http.MethodGet, path: "/test-tools/sbx/files/download", status: 200, auth: false, responseContentType: "application/octet-stream", response: `payload`},
	})

	// Then it is one file of that name in the directory
	require.NoError(t, err)
	got, err := os.ReadFile(filepath.Join(dest, name))
	require.NoError(t, err)
	require.Equal(t, "payload", string(got))
}

func TestToolboxCP_recursiveDownloadIntoDirectoryUsesAPlainName(t *testing.T) {
	// Given an archive and a destination directory
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "blob.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}))
	_, err := tw.Write([]byte("x"))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	frame := base64.RawURLEncoding.EncodeToString(archive.Bytes())
	dest := t.TempDir()

	// When a directory with an ordinary name is copied into it
	_, _, err = runToolboxCLI(t, []string{"sandbox", "cp", "-r", "sbx:/remote/reports", dest + string(filepath.Separator)}, []toolboxExpectedRequest{
		{method: http.MethodGet, path: "/sandboxes/sbx", status: 200, auth: true, response: toolboxSandboxDetailFixture("sbx", "linux", "running")},
		{method: http.MethodPost, path: "/test-tools/sbx/processes", status: 201, auth: true, query: map[string][]string{"logs": {"base64"}, "waitMs": {"1000"}}, response: `{"id":"proc","state":"terminal","kind":"exec","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z","reason":"exited","exitCode":0,"logs":{"frames":[{"cursor":"c1","channel":"stdout","timestamp":1,"data":"` + frame + `"}],"nextCursor":"c1","truncatedHead":false,"eof":true}}`},
	})

	// Then it lands under that name
	require.NoError(t, err)
	got, err := os.ReadFile(filepath.Join(dest, "reports", "blob.txt"))
	require.NoError(t, err)
	require.Equal(t, "x", string(got))
}

func requireOnlyEntry(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, name, entries[0].Name())
}
