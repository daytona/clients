// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package daytona

import (
	"context"
	"net"
	"os"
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

// withinDeadline runs run, failing the test instead of hanging when a FIFO is read. run must not
// call t.FailNow (require.*): it runs on another goroutine, so it returns its error instead.
func withinDeadline(t *testing.T, run func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the upload blocked on a special file")
		return nil
	}
}

func TestUploadLeavesSpecialFilesOut(t *testing.T) {
	contextDir := filepath.Join(t.TempDir(), "env")
	writeTestFile(t, filepath.Join(contextDir, "app.py"), "print(1)")
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), "*.log\n")
	makeSpecialFiles(t, contextDir)

	for _, dockerignorePath := range []string{"", filepath.Join(contextDir, ".dockerignore")} {
		store, storage := newContextStore(t)
		err := withinDeadline(t, func() error {
			_, err := storage.uploadContext(context.Background(), contextDir, "org-1", "env", dockerignorePath)
			return err
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"env", "env/.dockerignore", "env/app.py"}, store.names(t), dockerignorePath)
	}
}

func TestUploadRejectsASpecialFileSource(t *testing.T) {
	dir := t.TempDir()
	makeSpecialFiles(t, dir)
	writeTestFile(t, filepath.Join(dir, ".dockerignore"), "*.log\n")

	for _, name := range []string{"fifo", "sock"} {
		for _, dockerignorePath := range []string{"", filepath.Join(dir, ".dockerignore")} {
			store, storage := newContextStore(t)
			err := withinDeadline(t, func() error {
				_, err := storage.uploadContext(context.Background(), filepath.Join(dir, name), "org-1", name, dockerignorePath)
				return err
			})
			require.Error(t, err, "%s %q", name, dockerignorePath)
			assert.Contains(t, err.Error(), "not a regular file or directory")
			assert.Zero(t, store.puts)
		}
	}
}

func TestFromDockerfilePathRejectsAFIFO(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "Dockerfile"), 0o644))

	err := withinDeadline(t, func() error {
		_, err := FromDockerfilePath(filepath.Join(dir, "Dockerfile"))
		return err
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not a file")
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
	assert.Equal(t, []string{
		filepath.Join(root, "ctx[1]", "a.txt"),
		filepath.Join(root, "ctx[1]", "a.txt"),
		filepath.Join(root, "ctx[1]", "b.txt"),
	}, contextSources(img))
}

func TestFromDockerfilePathKeepsAContextPathThatIsNotUTF8(t *testing.T) {
	root := t.TempDir()
	contextDir := filepath.Join(root, "ctx\xff[1]")
	if err := os.MkdirAll(contextDir, 0o755); err != nil {
		t.Skipf("the filesystem does not accept the name: %v", err)
	}
	writeTestFile(t, filepath.Join(contextDir, "a.txt"), "a")
	dockerfile := writeDockerfile(t, filepath.Join(contextDir, "Dockerfile"), "FROM alpine\nCOPY *.txt /app/\n")

	img, err := FromDockerfilePath(dockerfile)

	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(contextDir, "a.txt")}, contextSources(img))
}

// A context source that is a symlink to a directory is archived as the link itself, with or
// without a .dockerignore, as the Python SDK's tarfile.add archives it.
func TestUploadArchivesASymlinkSourceAsTheLinkWithOrWithoutRules(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "real", "a.txt"), "a")
	writeTestFile(t, filepath.Join(root, "ctx", ".dockerignore"), "*.log\n")
	require.NoError(t, os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "ctx", "lnk")))

	for _, dockerignorePath := range []string{"", filepath.Join(root, "ctx", ".dockerignore")} {
		store, storage := newContextStore(t)
		_, err := storage.uploadContext(context.Background(), filepath.Join(root, "ctx", "lnk"), "org-1", "lnk", dockerignorePath)
		require.NoError(t, err)
		assert.Equal(t, []string{"lnk"}, store.names(t), dockerignorePath)
	}
}

func contextSources(img *DockerImage) []string {
	sources := []string{}
	for _, c := range img.Contexts() {
		sources = append(sources, c.SourcePath)
	}
	return sources
}
