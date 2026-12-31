// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package minio

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/pkg/dockerignore"
)

// writeTree writes files, given by slash-separated paths relative to dir.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Dir(path), filepath.Base(path), content)
	}
}

func TestProcessContextPathsKeepsApplyingASourceDirectorysOwnIgnoreFile(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"Dockerfile":          "FROM alpine\n",
		"src/.dockerignore":   "*.pem\n",
		"src/server.pem":      "EXCLUDED key",
		"src/keys/client.pem": "EXCLUDED nested key",
		"src/main.py":         "kept main",
	})
	t.Chdir(t.TempDir())

	// Earlier versions read src/.dockerignore for COPY src/ and for --context ./src, and matched
	// "*.pem" against the base name at any depth.
	entries := uploadContext(t, dir, []string{filepath.Join(dir, "src")})
	assertNothingExcluded(t, entries)
	assertKept(t, entries, "kept main")
}

func TestProcessContextPathsHonoursExceptionsInAnOwnIgnoreFile(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"Dockerfile":        "FROM alpine\n",
		"src/.dockerignore": "*.log\n!keep.log\n",
		"src/debug.log":     "EXCLUDED log",
		"src/keep.log":      "kept log",
	})
	t.Chdir(t.TempDir())

	entries := uploadContext(t, dir, []string{filepath.Join(dir, "src")})
	assertNothingExcluded(t, entries)
	assertKept(t, entries, "kept log")
}

func TestProcessContextPathsAppliesAnOwnIgnoreFileDockerRejects(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"Dockerfile":        "FROM alpine\n",
		"src/.dockerignore": "[\n*.pem\n",
		"src/server.pem":    "EXCLUDED key",
		"src/main.py":       "kept main",
	})
	t.Chdir(t.TempDir())

	entries := uploadContext(t, dir, []string{filepath.Join(dir, "src")})
	assertNothingExcluded(t, entries)
	assertKept(t, entries, "kept main")
}

func TestProcessContextPathsKeepsTheContextFileAsEarlierVersionsReadIt(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"Dockerfile":                 "FROM alpine\n",
		".dockerignore":              "node_modules\n",
		"node_modules/m/index.js":    "EXCLUDED module",
		"src/node_modules/m/main.js": "nested module",
		"app.py":                     "kept app",
	})
	t.Chdir(t.TempDir())

	// Earlier versions matched "node_modules" against the base name at any depth.
	entries := uploadContext(t, dir, []string{dir})
	assertKept(t, entries, "kept app")
	for name, content := range entries {
		if strings.Contains(content, "EXCLUDED") || content == "nested module" {
			t.Errorf("archive holds %s", name)
		}
	}

	// A Dockerfile-specific ignore file takes the place of .dockerignore, as Docker documents.
	writeFile(t, dir, "Dockerfile.dockerignore", "node_modules\n")
	entries = uploadContext(t, dir, []string{dir})
	assertNothingExcluded(t, entries)
	assertKept(t, entries, "kept app", "nested module")
}

func TestProcessContextPathsSkipsAnExcludedSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets in the file system are not portable to Windows")
	}
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"Dockerfile":    "FROM alpine\n",
		".dockerignore": "*.sock\n",
		"app.py":        "kept app",
	})
	listener, err := net.Listen("unix", filepath.Join(dir, "dev.sock"))
	if err != nil {
		t.Skipf("cannot create a unix socket: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	t.Chdir(t.TempDir())

	assertKept(t, uploadContext(t, dir, []string{dir}), "kept app")
}

func TestProcessContextPathsStoresLinksWithTheirTargets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"Dockerfile": "FROM alpine\n", "app.py": "kept app"})
	if err := os.Symlink("app.py", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())

	client, storage := newFakeStorage(t)
	rules, err := dockerignore.Load(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ProcessContextPaths(t.Context(), []string{dir}, rules, testOrgID, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if header := tarHeader(t, storage.uploadedArchive(t), "link"); header.Linkname != "app.py" {
		t.Errorf("link stored with target %q, want app.py", header.Linkname)
	}
}

// caseInsensitiveDir returns a directory whose entries are found in any case, or skips the test.
// macOS and Windows give one by default; on Linux, point CASE_INSENSITIVE_TEST_DIR at a directory
// with case folding on (for example on a tmpfs mounted with "casefold", after chattr +F).
func caseInsensitiveDir(t *testing.T) string {
	t.Helper()
	candidates := []string{t.TempDir()}
	if dir := os.Getenv("CASE_INSENSITIVE_TEST_DIR"); dir != "" {
		scratch, err := os.MkdirTemp(dir, "ctx-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(scratch) })
		candidates = append([]string{scratch}, candidates...)
	}
	for _, dir := range candidates {
		writeFile(t, dir, "probe", "")
		_, err := os.Stat(filepath.Join(dir, "PROBE"))
		_ = os.Remove(filepath.Join(dir, "probe"))
		if err == nil {
			return dir
		}
	}
	t.Skip("no case-insensitive directory available")
	return ""
}

func TestProcessContextPathsMatchesSourcesByTheirOnDiskSpelling(t *testing.T) {
	dir := caseInsensitiveDir(t)
	writeTree(t, dir, map[string]string{
		"Dockerfile":        "FROM alpine\n",
		".dockerignore":     ".env\nsecrets/\n",
		".env":              "EXCLUDED env",
		"secrets/token.txt": "EXCLUDED token",
		"app.py":            "kept app",
	})
	if runtime.GOOS != "windows" {
		if err := os.Symlink(".ENV", filepath.Join(dir, "env_link")); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(t.TempDir())

	for _, source := range []string{".ENV", "SECRETS/token.txt", "SECRETS", "Secrets/Token.txt", "env_link"} {
		path := filepath.Join(dir, filepath.FromSlash(source))
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		if entries := uploadContext(t, dir, []string{path}); len(entries) != 0 {
			t.Errorf("COPY %s uploaded %v", source, entries)
		}
	}
	assertKept(t, uploadContext(t, dir, []string{filepath.Join(dir, "APP.py")}), "kept app")
}

// Earlier versions skipped a directory matched by name at any depth with everything below it,
// whatever "!" rules the file held.
func TestProcessContextPathsKeepsSkippingDirectoriesEarlierVersionsSkipped(t *testing.T) {
	cases := []struct {
		name   string
		files  map[string]string
		source string
	}{
		{"root file with a wildcard exception", map[string]string{
			".dockerignore":                "node_modules\n!*.md\n",
			"src/node_modules/m/main.js":   "EXCLUDED module",
			"src/node_modules/m/README.md": "EXCLUDED module readme",
			"src/node_modules/NOTES.md":    "EXCLUDED module notes",
			"README.md":                    "kept readme",
		}, "."},
		{"root file with an any-depth exception", map[string]string{
			".dockerignore":                "build\nnode_modules\n!**/README.md\n",
			"src/build/out.o":              "EXCLUDED object",
			"src/build/README.md":          "EXCLUDED build readme",
			"src/node_modules/m/main.js":   "EXCLUDED module",
			"src/node_modules/m/README.md": "EXCLUDED module readme",
			"src/README.md":                "kept nested readme",
			"README.md":                    "kept readme",
		}, "."},
		{"own file with a wildcard exception", map[string]string{
			"src/.dockerignore":                 "node_modules\n!*.md\n!**/README.md\n",
			"src/lib/node_modules/m/main.js":    "EXCLUDED module",
			"src/lib/node_modules/m/README.md":  "EXCLUDED module readme",
			"src/lib/node_modules/CHANGELOG.md": "EXCLUDED module changelog",
			"src/README.md":                     "kept readme",
		}, "src"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.files["Dockerfile"] = "FROM alpine\n"
			writeTree(t, dir, tc.files)
			t.Chdir(t.TempDir())

			entries := uploadContext(t, dir, []string{filepath.Join(dir, tc.source)})
			assertNothingExcluded(t, entries)
			assertKept(t, entries, "kept readme")
		})
	}
}

// A "!" rule that re-includes what the same file's own rule excludes, as Docker reads it, still
// works where earlier versions skipped the directory.
func TestProcessContextPathsHonoursExceptionsToTheSameFilesExclusions(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"Dockerfile":                   "FROM alpine\n",
		".dockerignore":                "node_modules\n!node_modules/README.md\n",
		"node_modules/README.md":       "kept module readme",
		"node_modules/m/index.js":      "EXCLUDED module",
		"src/node_modules/m/README.md": "EXCLUDED nested readme",
	})
	t.Chdir(t.TempDir())

	entries := uploadContext(t, dir, []string{dir})
	assertNothingExcluded(t, entries)
	assertKept(t, entries, "kept module readme")
}

// filepath.Walk lists a directory before it calls the walk function for it, so the listing error
// reaches the call that decides whether the directory is excluded.
func TestProcessContextPathsSkipsAnExcludedDirectoryThatCannotBeListed(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions are not enforced")
	}
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"Dockerfile":    "FROM alpine\n",
		".dockerignore": "data\n",
		"data/db.bin":   "EXCLUDED data",
		"app.py":        "kept app",
	})
	if err := os.Chmod(filepath.Join(dir, "data"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "data"), 0o755) })
	t.Chdir(t.TempDir())

	assertKept(t, uploadContext(t, dir, []string{dir}), "kept app")
}

func TestProcessContextPathsMatchesSourcesWhoseLinksSpellTheContextInAnotherCase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}
	base := caseInsensitiveDir(t)
	dir := filepath.Join(base, "Proj")
	writeTree(t, dir, map[string]string{
		"Dockerfile":        "FROM alpine\n",
		".dockerignore":     ".env\nsecrets/\n",
		".env":              "EXCLUDED env",
		"secrets/token.txt": "EXCLUDED token",
		"app.py":            "kept app",
	})
	for link, target := range map[string]string{
		"rel_upper": "../PROJ/secrets",
		"abs_alias": filepath.Join(base, "PROJ"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(t.TempDir())

	for _, contextDir := range []string{dir, filepath.Join(base, "proj")} {
		for _, source := range []string{"rel_upper/token.txt", "abs_alias/.env", "abs_alias/secrets"} {
			path := filepath.Join(contextDir, filepath.FromSlash(source))
			if entries := uploadContext(t, contextDir, []string{path}); len(entries) != 0 {
				t.Errorf("context %s, source %s uploaded %v", contextDir, source, entries)
			}
		}
		assertKept(t, uploadContext(t, contextDir, []string{filepath.Join(contextDir, "abs_alias", "app.py")}), "kept app")
	}
}
