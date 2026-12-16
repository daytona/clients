// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
)

func writeContextFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}

func uploadedEntries(t *testing.T, upload imageContextUpload) ([]string, int64) {
	t.Helper()
	reader, err := upload.open()
	require.NoError(t, err)
	defer reader.Close()
	raw, err := io.ReadAll(reader)
	require.NoError(t, err)
	tr := tar.NewReader(bytes.NewReader(raw))
	var names []string
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		names = append(names, header.Name)
	}
	sort.Strings(names)
	return names, int64(len(raw))
}

func TestImageBuildContext_honoursDockerignore(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{
		".dockerignore":          "# local only\n.env\n.git\n*.log\nsecrets\n!secrets/public.pem\nDockerfile\n",
		"Dockerfile":             "FROM scratch\n",
		".env":                   "TOKEN=fixture-not-a-secret\n",
		".git/config":            "[core]\n",
		"app.log":                "noise",
		"src/main.go":            "package main\n",
		"src/debug.log":          "kept: * stays in one segment\n",
		"secrets/private.key":    "fixture",
		"secrets/public.pem":     "fixture",
		"secrets/nested/key.pem": "fixture",
	})

	upload, err := imageContextUploadForPath(root, "Dockerfile")
	require.NoError(t, err)
	names, _ := uploadedEntries(t, upload)

	require.Equal(t, []string{
		".dockerignore", // always sent, like the Dockerfile
		"Dockerfile",
		"secrets/", // written before its re-included child
		"secrets/public.pem",
		"src/",
		"src/debug.log",
		"src/main.go",
	}, names)
}

func TestImageBuildContext_sizeCheckCountsOnlyUploadedEntries(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{
		".dockerignore": "big/\n",
		"Dockerfile":    "FROM scratch\n",
	})
	big := filepath.Join(root, "big", "blob.bin")
	require.NoError(t, os.MkdirAll(filepath.Dir(big), 0o755))
	f, err := os.Create(big)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(imageContextDirectMaxBytes+1))
	require.NoError(t, f.Close())

	upload, err := imageContextUploadForPath(root, "Dockerfile")
	require.NoError(t, err, "an ignored file does not count against the limit")
	names, size := uploadedEntries(t, upload)
	require.Equal(t, []string{".dockerignore", "Dockerfile"}, names)
	require.Equal(t, upload.size, size, "the size check predicts the uploaded archive exactly")

	require.NoError(t, os.Remove(filepath.Join(root, ".dockerignore")))
	_, err = imageContextUploadForPath(root, "Dockerfile")
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "without the ignore file the context is too large")
}

func TestImageBuildContext_dockerfileSpecificIgnoreFileWins(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{
		".dockerignore":                     "a.txt\n",
		"build/app.Dockerfile":              "FROM scratch\n",
		"build/app.Dockerfile.dockerignore": "b.txt\nbuild\n",
		"a.txt":                             "a",
		"b.txt":                             "b",
	})

	upload, err := imageContextUploadForPath(root, "build/app.Dockerfile")
	require.NoError(t, err)
	names, _ := uploadedEntries(t, upload)
	require.Equal(t, []string{
		".dockerignore",
		"a.txt", // the root file does not apply when the Dockerfile has its own
		"build/",
		"build/app.Dockerfile",
		"build/app.Dockerfile.dockerignore",
	}, names)
}

func TestImageBuildContext_wildcardExceptionReachesIntoExcludedDirectories(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{
		".dockerignore":          "vendor\n!**/LICENSE\n",
		"Dockerfile":             "FROM scratch\n",
		"vendor/lib/code.go":     "package lib\n",
		"vendor/lib/LICENSE":     "license",
		"vendor/other/notes.txt": "x",
	})
	upload, err := imageContextUploadForPath(root, "Dockerfile")
	require.NoError(t, err)
	names, _ := uploadedEntries(t, upload)
	require.Equal(t, []string{".dockerignore", "Dockerfile", "vendor/", "vendor/lib/", "vendor/lib/LICENSE"}, names)
}

func TestImageBuildContext_withoutIgnoreFileUploadsEverything(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{"Dockerfile": "FROM scratch\n", ".env": "x"})
	upload, err := imageContextUploadForPath(root, "Dockerfile")
	require.NoError(t, err)
	names, _ := uploadedEntries(t, upload)
	require.Equal(t, []string{".env", "Dockerfile"}, names)
}

func TestImageBuildContext_invalidPatternIsAUsageError(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{"Dockerfile": "FROM scratch\n", ".dockerignore": "[a-\n"})
	_, err := imageContextUploadForPath(root, "Dockerfile")
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Contains(t, err.Error(), ".dockerignore")
}

// `!config` re-includes the directory, not the secrets the other patterns
// exclude inside it: what `docker build` (BuildKit) sends.
func TestImageBuildContext_exceptionForADirectoryKeepsItsSecretsOut(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{
		".dockerignore":     "**/*.pem\n**/.env\n!config\n",
		"Dockerfile":        "FROM scratch\n",
		"config/server.pem": "fixture",
		"config/.env":       "fixture",
		"config/app.yaml":   "a: 1\n",
	})
	upload, err := imageContextUploadForPath(root, "Dockerfile")
	require.NoError(t, err)
	names, _ := uploadedEntries(t, upload)
	require.Equal(t, []string{".dockerignore", "Dockerfile", "config/", "config/app.yaml"}, names)
}

// The Dockerfile is uploaded even when its name holds pattern characters and
// an ignore pattern excludes its directory.
func TestImageBuildContext_dockerfileWithPatternCharactersIsAlwaysUploaded(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{
		".dockerignore":   "d\n",
		"d/Docker[1]file": "FROM scratch\n",
		"d/other":         "x",
	})
	upload, err := imageContextUploadForPath(root, "d/Docker[1]file")
	require.NoError(t, err)
	names, _ := uploadedEntries(t, upload)
	require.Equal(t, []string{".dockerignore", "d/", "d/Docker[1]file"}, names)
}

// A pattern that cannot be matched fails the build only when the walk
// evaluates it, as `docker build` does.
func TestImageBuildContext_unmatchablePatternFailsOnlyWhenEvaluated(t *testing.T) {
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{".dockerignore": "foo\\q\n", "Dockerfile": "FROM scratch\n"})
	_, err := imageContextUploadForPath(root, "Dockerfile")
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Contains(t, err.Error(), ".dockerignore")
	require.Contains(t, err.Error(), "invalid pattern")

	root = t.TempDir()
	writeContextFiles(t, root, map[string]string{".dockerignore": "a\n!foo\\q\n", "Dockerfile": "FROM scratch\n", "b": "x"})
	upload, err := imageContextUploadForPath(root, "Dockerfile")
	require.NoError(t, err, "an exception that is never evaluated is harmless")
	names, _ := uploadedEntries(t, upload)
	require.Equal(t, []string{".dockerignore", "Dockerfile", "b"}, names)
}

// An ignore file is read only when it resolves to a regular file inside the
// context: a link that leaves it, directly or through a linked directory,
// fails as a usage error before a pattern is parsed, naming no line of the
// file it reaches, and nothing is uploaded.
func TestImageBuild_refusesAnIgnoreFileOutsideTheContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	for _, ignore := range []string{".dockerignore", "Dockerfile.dockerignore"} {
		for _, shape := range []string{"direct", "absolute", "through a directory link"} {
			t.Run(ignore+" "+shape, func(t *testing.T) {
				root := t.TempDir()
				outside := filepath.Join(root, "outside")
				// An invalid first line: parsing it would print it.
				writeContextFiles(t, outside, map[string]string{"list": "[outside-line\nb.txt\n"})
				contextDir := filepath.Join(root, "context")
				writeContextFiles(t, contextDir, map[string]string{"Dockerfile": "FROM scratch\n", "b.txt": "b"})
				link := filepath.Join(contextDir, ignore)
				switch shape {
				case "direct":
					require.NoError(t, os.Symlink(filepath.Join("..", "outside", "list"), link))
				case "absolute":
					require.NoError(t, os.Symlink(filepath.Join(outside, "list"), link))
				default:
					require.NoError(t, os.Symlink(filepath.Join("..", "outside"), filepath.Join(contextDir, "linked")))
					require.NoError(t, os.Symlink(filepath.Join("linked", "list"), link))
				}

				_, err := imageContextUploadForPath(contextDir, "Dockerfile")
				require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
				require.ErrorContains(t, err, ignore)
				require.NotContains(t, err.Error(), "outside-line")

				f := newFakeAPI(t)
				stdout, stderr, code := run(t, cfgDir(t), nil,
					"--api-url", f.srv.URL,
					"--api-key", "k",
					"image", "build", "img", "--dockerfile", "Dockerfile", "--context", contextDir, "--no-wait",
				)
				require.Equal(t, cerr.ExitUsage, code)
				require.Empty(t, stdout)
				require.Contains(t, stderr, ignore)
				require.NotContains(t, stderr, "outside-line")
				require.Empty(t, f.requests)
			})
		}
	}
}

// The same holds for a link loop and for an ignore file that is not a
// regular file; a link inside the context, or one that dangles inside it,
// keeps working as before.
func TestImageBuildContext_ignoreFileLinksInsideTheContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	root := t.TempDir()
	writeContextFiles(t, root, map[string]string{"Dockerfile": "FROM scratch\n", "lists/ignore": "a.txt\n", "a.txt": "a", "b.txt": "b"})
	require.NoError(t, os.Symlink(filepath.Join("lists", "ignore"), filepath.Join(root, ".dockerignore")))
	upload, err := imageContextUploadForPath(root, "Dockerfile")
	require.NoError(t, err)
	names, _ := uploadedEntries(t, upload)
	require.Equal(t, []string{".dockerignore", "Dockerfile", "b.txt", "lists/", "lists/ignore"}, names)

	root = t.TempDir()
	writeContextFiles(t, root, map[string]string{"Dockerfile": "FROM scratch\n", ".dockerignore": "a.txt\n", "a.txt": "a"})
	require.NoError(t, os.Symlink("missing", filepath.Join(root, "Dockerfile.dockerignore")))
	upload, err = imageContextUploadForPath(root, "Dockerfile")
	require.NoError(t, err, "a dangling Dockerfile-specific ignore file falls through to .dockerignore")
	names, _ = uploadedEntries(t, upload)
	require.Equal(t, []string{".dockerignore", "Dockerfile", "Dockerfile.dockerignore"}, names)

	for _, target := range []string{filepath.Join("..", "missing"), filepath.Join(t.TempDir(), "missing"), filepath.Join("linked", "missing")} {
		root = t.TempDir()
		writeContextFiles(t, root, map[string]string{"Dockerfile": "FROM scratch\n", ".dockerignore": "a.txt\n"})
		require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, "linked")))
		require.NoError(t, os.Symlink(target, filepath.Join(root, "Dockerfile.dockerignore")))
		_, err = imageContextUploadForPath(root, "Dockerfile")
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "a link that dangles outside the context: %s", target)
		require.ErrorContains(t, err, "Dockerfile.dockerignore")
	}

	root = t.TempDir()
	writeContextFiles(t, root, map[string]string{"Dockerfile": "FROM scratch\n"})
	require.NoError(t, os.Symlink(".dockerignore", filepath.Join(root, ".dockerignore")))
	_, err = imageContextUploadForPath(root, "Dockerfile")
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "a link loop")

	root = t.TempDir()
	writeContextFiles(t, root, map[string]string{"Dockerfile": "FROM scratch\n", ".dockerignore/x": "x"})
	_, err = imageContextUploadForPath(root, "Dockerfile")
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "a directory")
	require.ErrorContains(t, err, ".dockerignore")
}

// A failure to read the ignore file that is not about where it resolves
// keeps its cause.
func TestImageBuildContext_ignoreFileReadFailureKeepsItsCause(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("name length limits differ on Windows")
	}
	root := t.TempDir()
	// The Dockerfile name fits a file name; with ".dockerignore" it does not.
	dockerfile := strings.Repeat("d", 250)
	writeContextFiles(t, root, map[string]string{dockerfile: "FROM scratch\n"})
	_, err := imageContextUploadForPath(root, dockerfile)
	require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
	require.ErrorIs(t, err, syscall.ENAMETOOLONG)
	require.NotContains(t, err.Error(), "inside the build context")
}
