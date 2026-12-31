// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	stderrors "errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daytona/clients/sdk-go/pkg/options"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeDockerfile(t *testing.T, path, content string) string {
	t.Helper()
	writeTestFile(t, path, content)
	return path
}

func archivePathsOf(img *DockerImage) []string {
	paths := []string{}
	for _, c := range img.Contexts() {
		paths = append(paths, c.ArchivePath)
	}
	return paths
}

func TestFromDockerfileTextDoesNotDiscoverSources(t *testing.T) {
	// FromDockerfile takes Dockerfile text and keeps doing so.
	img := FromDockerfile("FROM alpine\nCOPY . /app")

	assert.Equal(t, "FROM alpine\nCOPY . /app", img.Dockerfile())
	assert.Empty(t, img.Contexts())
}

func TestFromDockerfilePathReadsTheDockerfileAndItsCopySources(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "app.py"), "print('hello')")
	content := "FROM python:3.12\nCOPY . /app\n"
	dockerfile := writeDockerfile(t, filepath.Join(dir, "Dockerfile"), content)

	img, err := FromDockerfilePath(dockerfile)

	require.NoError(t, err)
	assert.Equal(t, content, img.Dockerfile())
	require.Len(t, img.Contexts(), 1)
	assert.Equal(t, DockerImageContext{
		SourcePath:       dir,
		ArchivePath:      ".",
		DockerignorePath: filepath.Join(dir, ".dockerignore"),
	}, img.Contexts()[0])
}

func TestFromDockerfilePathPrefersTheDockerfileSpecificDockerignore(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".dockerignore"), ".venv\n")
	writeTestFile(t, filepath.Join(dir, "app.Dockerfile.dockerignore"), "*.log\n")
	dockerfile := writeDockerfile(t, filepath.Join(dir, "app.Dockerfile"), "FROM python:3.12\nCOPY . /app\n")

	img, err := FromDockerfilePath(dockerfile)

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "app.Dockerfile.dockerignore"), img.Contexts()[0].DockerignorePath)
}

func TestFromDockerfilePathAppliesTheDockerignoreToTheUpload(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".venv", "bin", "python3"), "host interpreter")
	writeTestFile(t, filepath.Join(dir, "app.py"), "print('hello')")
	writeTestFile(t, filepath.Join(dir, ".dockerignore"), ".venv/\n")
	dockerfile := writeDockerfile(t, filepath.Join(dir, "Dockerfile"), "FROM python:3.12\nCOPY . /app\n")
	img, err := FromDockerfilePath(dockerfile)
	require.NoError(t, err)
	store, storage := newContextStore(t)

	c := img.Contexts()[0]
	_, err = storage.uploadContext(context.Background(), c.SourcePath, "org-1", c.ArchivePath, c.DockerignorePath)

	require.NoError(t, err)
	assert.Equal(t, []string{".", ".dockerignore", "Dockerfile", "app.py"}, store.names(t))
}

func TestFromDockerfilePathUploadsEveryMatchOfACopyGlob(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "app.py"), "print(1)")
	writeTestFile(t, filepath.Join(dir, "test_app.py"), "assert True")
	writeTestFile(t, filepath.Join(dir, ".dockerignore"), "test_*.py\n")
	dockerfile := writeDockerfile(t, filepath.Join(dir, "Dockerfile"), "FROM python:3.12\nCOPY *.py /app/\n")
	img, err := FromDockerfilePath(dockerfile)
	require.NoError(t, err)
	require.Equal(t, []string{"app.py", "test_app.py"}, archivePathsOf(img))

	archives := map[string][]string{}
	for _, c := range img.Contexts() {
		store, storage := newContextStore(t)
		_, err := storage.uploadContext(context.Background(), c.SourcePath, "org-1", c.ArchivePath, c.DockerignorePath)
		require.NoError(t, err)
		archives[c.ArchivePath] = store.names(t)
	}

	assert.Equal(t, map[string][]string{"app.py": {"app.py"}, "test_app.py": {}}, archives)
}

func TestFromDockerfilePathKeepsLocalAdditionsUnfiltered(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".dockerignore"), "*\n")
	writeTestFile(t, filepath.Join(dir, "app.py"), "print(1)")
	dockerfile := writeDockerfile(t, filepath.Join(dir, "Dockerfile"), "FROM python:3.12\n")

	img, err := FromDockerfilePath(dockerfile)
	require.NoError(t, err)
	img.AddLocalFile(filepath.Join(dir, "app.py"), "/app/app.py")

	require.Len(t, img.Contexts(), 1)
	c := img.Contexts()[0]
	assert.Empty(t, c.DockerignorePath)
	store, storage := newContextStore(t)
	_, err = storage.uploadContext(context.Background(), c.SourcePath, "org-1", c.ArchivePath, c.DockerignorePath)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.ToSlash(c.ArchivePath)}, store.names(t))
}

func TestFromDockerfilePathArchivesNestedSourcesAtTheirDockerfilePath(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "src", "app.py"), "print(1)")
	writeTestFile(t, filepath.Join(dir, "src", "lib", "util.py"), "print(2)")
	writeTestFile(t, filepath.Join(dir, "src", "debug.log"), "log")
	writeTestFile(t, filepath.Join(dir, "src", "lib", "trace.log"), "log")
	writeTestFile(t, filepath.Join(dir, "src", "lib", "cache", "x.pyc"), "x")
	// Rules for files inside the nested COPY directory apply as well.
	writeTestFile(t, filepath.Join(dir, ".dockerignore"), "src/*.log\nsrc/lib/*.log\n**/cache\n")
	dockerfile := writeDockerfile(t, filepath.Join(dir, "Dockerfile"), "FROM python:3.12\nCOPY src/app.py /app/\nCOPY src/lib /app/lib\n")
	img, err := FromDockerfilePath(dockerfile)
	require.NoError(t, err)

	archives := [][]string{}
	for _, c := range img.Contexts() {
		store, storage := newContextStore(t)
		_, err := storage.uploadContext(context.Background(), c.SourcePath, "org-1", c.ArchivePath, c.DockerignorePath)
		require.NoError(t, err)
		archives = append(archives, store.names(t))
	}

	assert.Equal(t, [][]string{{"src/app.py"}, {"src/lib", "src/lib/util.py"}}, archives)
}

func TestFromDockerfilePathParsesCopyForms(t *testing.T) {
	tests := []struct {
		name       string
		dockerfile string
		expected   []string
	}{
		{"json array", "FROM python:3.12\nCOPY [\"a.txt\", \"dir with space/b.txt\", \"/app/\"]\n", []string{"a.txt", "dir with space/b.txt"}},
		{"backslash continued", "FROM python:3.12\nCOPY a.txt \\\n    b.txt \\\n    /app/\n", []string{"a.txt", "b.txt"}},
		{"unparseable", "FROM python:3.12\nCOPY \"unterminated /app/\n", []string{}},
		{"comment inside continued", "FROM python:3.12\nCOPY a.txt \\\n    # a comment inside the instruction\n    /app/\n", []string{"a.txt"}},
		{"blank line inside continued", "FROM python:3.12\nCOPY a.txt \\\n\n    /app/\n", []string{"a.txt"}},
		{"comment ending with backslash", "FROM python:3.12\n# see C:\\\nCOPY a.txt /app/\n", []string{"a.txt"}},
		{"boolean flag", "FROM python:3.12\nCOPY --link a.txt /app/\n", []string{"a.txt"}},
		{"json array after flags", "FROM python:3.12\nCOPY --chown=1000:1000 --link [\"a.txt\", \"/app/\"]\n", []string{"a.txt"}},
		{"from another stage", "FROM python:3.12\nCOPY --from=build /out /app/\n", []string{}},
		{"heredoc", "FROM python:3.12\nCOPY <<EOF /app/a.txt\nhello\nEOF\n", []string{}},
		{"lowercase and quoted", "FROM python:3.12\ncopy 'dir with space/b.txt' \"a.txt\" /app/\n", []string{"dir with space/b.txt", "a.txt"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "a.txt"), "a")
			writeTestFile(t, filepath.Join(dir, "b.txt"), "b")
			writeTestFile(t, filepath.Join(dir, "dir with space", "b.txt"), "b")
			dockerfile := writeDockerfile(t, filepath.Join(dir, "Dockerfile"), tt.dockerfile)

			img, err := FromDockerfilePath(dockerfile)

			require.NoError(t, err)
			assert.Equal(t, tt.expected, archivePathsOf(img))
		})
	}
}

func TestFromDockerfilePathArchivesAnAbsoluteSourceAtItsPath(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	writeTestFile(t, outside, "credential")
	dockerfile := writeDockerfile(t, filepath.Join(dir, "Dockerfile"), "FROM python:3.12\nCOPY "+filepath.ToSlash(outside)+" /app/\n")

	img, err := FromDockerfilePath(dockerfile)

	require.NoError(t, err)
	require.Len(t, img.Contexts(), 1)
	assert.Equal(t, outside, img.Contexts()[0].SourcePath)
	withoutVolume := filepath.ToSlash(outside[len(filepath.VolumeName(outside)):])
	assert.Equal(t, strings.TrimLeft(withoutVolume, "/"), img.Contexts()[0].ArchivePath)
}

func TestFromDockerfilePathReadsASourceOutsideTheContextByDefault(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "secret.txt"), "credential")
	dockerfile := writeDockerfile(t, filepath.Join(root, "repo", "Dockerfile"), "FROM python:3.12\nCOPY ../secret.txt /app/\n")

	img, err := FromDockerfilePath(dockerfile)

	require.NoError(t, err)
	require.Len(t, img.Contexts(), 1)
	assert.Equal(t, filepath.Join(root, "secret.txt"), img.Contexts()[0].SourcePath)
}

func TestFromDockerfilePathStrictContext(t *testing.T) {
	rejected := map[string]string{
		"parent traversal":           "COPY ../secret.txt /app/",
		"absolute":                   "COPY /nonexistent/secret.txt /app/",
		"escaping and absent":        "COPY ../nope.txt /app/",
		"windows parent traversal":   `COPY "..\\secret.txt" /app/`,
		"windows root":               `COPY "\\foo" /app/`,
		"windows drive":              `COPY "C:\\x" /app/`,
		"windows nested traversal":   `COPY "..\\..\\x" /app/`,
		"through a symlinked parent": "COPY dirlink/secret.txt /app/",
	}
	for name, instruction := range rejected {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "secret.txt"), "credential")
			writeTestFile(t, filepath.Join(root, "outside", "secret.txt"), "credential")
			dockerfile := writeDockerfile(t, filepath.Join(root, "repo", "Dockerfile"), "FROM python:3.12\n"+instruction+"\n")
			if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(root, "repo", "dirlink")); err != nil {
				t.Skipf("symlinks are not available: %v", err)
			}

			_, err := FromDockerfilePath(dockerfile, options.WithStrictContext())

			require.Error(t, err)
			assert.Contains(t, err.Error(), "forbidden path outside the build context")
		})
	}

	t.Run("inside the context", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "a.txt"), "a")
		dockerfile := writeDockerfile(t, filepath.Join(dir, "Dockerfile"), "FROM python:3.12\nCOPY a.txt /app/\n")

		img, err := FromDockerfilePath(dockerfile, options.WithStrictContext())

		require.NoError(t, err)
		assert.Equal(t, []string{"a.txt"}, archivePathsOf(img))
	})
}

func TestFromDockerfilePathStrictContextCoversTheDockerfile(t *testing.T) {
	setup := func(t *testing.T, target string) (string, string) {
		t.Helper()
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, "outside.txt"), "FROM alpine\n")
		require.NoError(t, os.MkdirAll(filepath.Join(root, "repo"), 0o755))
		if target == "" {
			target = filepath.Join(root, "outside.txt")
		}
		dockerfile := filepath.Join(root, "repo", "Dockerfile")
		if err := os.Symlink(target, dockerfile); err != nil {
			t.Skipf("symlinks are not available: %v", err)
		}
		return root, dockerfile
	}

	for name, target := range map[string]string{"relative link": filepath.Join("..", "outside.txt"), "absolute link": ""} {
		t.Run(name, func(t *testing.T) {
			_, dockerfile := setup(t, target)

			_, err := FromDockerfilePath(dockerfile, options.WithStrictContext())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "forbidden path outside the build context")

			img, err := FromDockerfilePath(dockerfile)
			require.NoError(t, err)
			assert.Equal(t, "FROM alpine\n", img.Dockerfile())
		})
	}

	t.Run("link inside the directory", func(t *testing.T) {
		root, dockerfile := setup(t, "build.Dockerfile")
		writeTestFile(t, filepath.Join(root, "repo", "build.Dockerfile"), "FROM debian\n")

		img, err := FromDockerfilePath(dockerfile, options.WithStrictContext())
		require.NoError(t, err)
		assert.Equal(t, "FROM debian\n", img.Dockerfile())
	})

	t.Run("directory reached through a link", func(t *testing.T) {
		root := t.TempDir()
		writeDockerfile(t, filepath.Join(root, "repo", "Dockerfile"), "FROM debian\n")
		if err := os.Symlink(filepath.Join(root, "repo"), filepath.Join(root, "repo-link")); err != nil {
			t.Skipf("symlinks are not available: %v", err)
		}

		img, err := FromDockerfilePath(filepath.Join(root, "repo-link", "Dockerfile"), options.WithStrictContext())
		require.NoError(t, err)
		assert.Equal(t, "FROM debian\n", img.Dockerfile())
	})
}

func TestFromDockerfilePathRejectsAMissingDockerfileOrADirectory(t *testing.T) {
	_, err := FromDockerfilePath(filepath.Join(t.TempDir(), "Dockerfile"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not exist")
	assert.True(t, stderrors.Is(err, fs.ErrNotExist))

	_, err = FromDockerfilePath(t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not a file")
}
