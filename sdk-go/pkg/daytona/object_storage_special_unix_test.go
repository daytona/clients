// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package daytona

import (
	"context"
	"net"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makeSpecialFiles puts a FIFO and a Unix socket into dir.
func makeSpecialFiles(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o644))
	listener, err := net.Listen("unix", filepath.Join(dir, "sock"))
	if err != nil {
		t.Skipf("unix sockets are not available: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
}

// withinDeadline fails the test instead of hanging when a FIFO is read.
func withinDeadline(t *testing.T, run func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the upload blocked on a special file")
	}
}

func TestUploadLeavesSpecialFilesOut(t *testing.T) {
	contextDir := filepath.Join(t.TempDir(), "env")
	writeTestFile(t, filepath.Join(contextDir, "app.py"), "print(1)")
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), "*.log\n")
	makeSpecialFiles(t, contextDir)

	for _, dockerignorePath := range []string{"", filepath.Join(contextDir, ".dockerignore")} {
		store, storage := newContextStore(t)
		withinDeadline(t, func() {
			_, err := storage.uploadContext(context.Background(), contextDir, "org-1", "env", dockerignorePath)
			require.NoError(t, err)
		})
		assert.Equal(t, []string{"env", "env/.dockerignore", "env/app.py"}, store.names(t), dockerignorePath)
	}
}

func TestUploadRejectsASpecialFileSource(t *testing.T) {
	dir := t.TempDir()
	makeSpecialFiles(t, dir)
	_, storage := newContextStore(t)

	withinDeadline(t, func() {
		_, err := storage.Upload(context.Background(), filepath.Join(dir, "fifo"), "org-1", "fifo")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a regular file or directory")
	})
}

func TestFromDockerfilePathRejectsAFIFO(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "Dockerfile"), 0o644))

	withinDeadline(t, func() {
		_, err := FromDockerfilePath(filepath.Join(dir, "Dockerfile"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not a file")
	})
}

func TestFromDockerfilePathMatchesTheContextDirectoryLiterally(t *testing.T) {
	root := t.TempDir()
	// "ctx[1]" read as a pattern matches "ctx1", a different directory.
	writeTestFile(t, filepath.Join(root, "ctx1", "a.txt"), "wrong")
	writeTestFile(t, filepath.Join(root, "ctx[1]", "a.txt"), "right")
	writeTestFile(t, filepath.Join(root, "ctx[1]", "b.txt"), "right")
	dockerfile := writeDockerfile(t, filepath.Join(root, "ctx[1]", "Dockerfile"), "FROM alpine\nCOPY a.txt *.txt /app/\n")

	img, err := FromDockerfilePath(dockerfile)

	require.NoError(t, err)
	sources := []string{}
	for _, c := range img.Contexts() {
		sources = append(sources, c.SourcePath)
	}
	assert.Equal(t, []string{
		filepath.Join(root, "ctx[1]", "a.txt"),
		filepath.Join(root, "ctx[1]", "a.txt"),
		filepath.Join(root, "ctx[1]", "b.txt"),
	}, sources)
}
