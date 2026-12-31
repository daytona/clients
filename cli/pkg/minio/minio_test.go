// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package minio

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/cli/pkg/dockerignore"
)

const testOrgID = "test-org"

type fakeStorage struct {
	mu       sync.Mutex
	objects  map[string][]byte
	putCount int
	failPuts bool
}

func newFakeStorage(t *testing.T) (*Client, *fakeStorage) {
	t.Helper()

	storage := &fakeStorage{objects: map[string][]byte{}}
	server := httptest.NewServer(http.HandlerFunc(storage.serve))
	t.Cleanup(server.Close)

	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("failed to parse test server url: %v", err)
	}

	client, err := NewClient(endpoint.Host, "access-key", "secret-key", "bucket", false, "")
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	return client, storage
}

func (f *fakeStorage) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("location") {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><LocationConstraint>us-east-1</LocationConstraint>`)
		return
	}

	if r.Method != http.MethodPut {
		w.WriteHeader(http.StatusOK)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		body, err = decodeAWSChunked(body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.failPuts {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`)
		return
	}

	f.putCount++
	f.objects[strings.TrimPrefix(r.URL.Path, "/")] = body
	w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
	w.WriteHeader(http.StatusOK)
}

// decodeAWSChunked unwraps the `aws-chunked` framing the storage client uses
// when streaming a signed payload over plain HTTP.
func decodeAWSChunked(body []byte) ([]byte, error) {
	payload := []byte{}
	for {
		end := bytes.Index(body, []byte("\r\n"))
		if end < 0 {
			return nil, errors.New("truncated chunk header")
		}

		sizeField, _, _ := strings.Cut(string(body[:end]), ";")
		size, err := strconv.ParseInt(sizeField, 16, 64)
		if err != nil {
			return nil, err
		}

		body = body[end+2:]
		if size == 0 {
			return payload, nil
		}
		if int64(len(body)) < size+2 {
			return nil, errors.New("truncated chunk body")
		}

		payload = append(payload, body[:size]...)
		body = body[size+2:]
	}
}

func (f *fakeStorage) setFailPuts(fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPuts = fail
}

func (f *fakeStorage) puts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.putCount
}

func (f *fakeStorage) archives() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()

	archives := map[string][]byte{}
	for name, content := range f.objects {
		if strings.HasSuffix(name, "/"+CONTEXT_TAR_FILE_NAME) {
			archives[name] = content
		}
	}
	return archives
}

func (f *fakeStorage) uploadedArchive(t *testing.T) []byte {
	t.Helper()

	archives := f.archives()
	if len(archives) != 1 {
		t.Fatalf("expected exactly one uploaded archive, got %d", len(archives))
	}
	for _, content := range archives {
		return content
	}
	return nil
}

// tarEntries tolerates a missing end-of-archive trailer: the tar writer is
// closed after the upload, so the uploaded bytes stop after the last entry.
// All entries themselves are complete and readable.
func tarEntries(t *testing.T, archive []byte) map[string]string {
	t.Helper()

	entries := map[string]string{}
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return entries
		}
		if err != nil {
			t.Fatalf("failed to read archive: %v", err)
		}

		content, err := io.ReadAll(reader)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("failed to read archive entry %s: %v", header.Name, err)
		}
		entries[header.Name] = string(content)
	}
}

func tarHeader(t *testing.T, archive []byte, name string) *tar.Header {
	t.Helper()

	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("archive has no entry %q", name)
		}
		if err != nil {
			t.Fatalf("failed to read archive: %v", err)
		}
		if header.Name == name {
			return header
		}
	}
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write %s: %v", name, err)
	}
}

func assertNoContextArchives(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("failed to read %s: %v", dir, err)
	}
	for _, entry := range entries {
		if isContextArchiveFile(entry.Name()) {
			t.Errorf("context archive %q was left behind in %s", entry.Name(), dir)
		}
	}
}

func TestProcessDirectoryProducesStableHashAcrossRuns(t *testing.T) {
	client, _ := newFakeStorage(t)

	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	t.Chdir(t.TempDir())

	first, err := client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{})
	if err != nil {
		t.Fatalf("first ProcessDirectory returned an error: %v", err)
	}

	// A run must not change the context directory in a way that alters the next
	// run's hash, otherwise an unchanged context is re-uploaded every time.
	time.Sleep(1100 * time.Millisecond)

	second, err := client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{})
	if err != nil {
		t.Fatalf("second ProcessDirectory returned an error: %v", err)
	}

	if first[0] != second[0] {
		t.Errorf("hash of an unchanged context changed between runs: %s then %s", first[0], second[0])
	}
}

func TestProcessDirectoryKeepsRootEntryTypeForSymlinkedContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}

	client, storage := newFakeStorage(t)

	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("failed to create context directory: %v", err)
	}
	writeFile(t, realDir, "Dockerfile", "FROM alpine\n")

	link := filepath.Join(root, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatalf("failed to create symlink: %v", err)
	}
	t.Chdir(t.TempDir())

	if _, err := client.ProcessDirectory(context.Background(), link, testOrgID, map[string]bool{}, dockerignore.Source{}); err != nil {
		t.Fatalf("ProcessDirectory returned an error: %v", err)
	}

	// The walk reports the root as a symlink, so the archive must record it as
	// one. Recording the target's directory metadata instead would replace the
	// entry with an empty directory. Resolving symlinked context roots so their
	// contents are archived is a separate, pre-existing gap.
	header := tarHeader(t, storage.uploadedArchive(t), ".")
	if header.Typeflag != tar.TypeSymlink {
		t.Errorf("root entry typeflag = %q, want %q", header.Typeflag, tar.TypeSymlink)
	}
}

func TestProcessDirectoryRestoresSymlinkTargetTimestamp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}

	client, _ := newFakeStorage(t)

	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("failed to create context directory: %v", err)
	}
	writeFile(t, realDir, "Dockerfile", "FROM alpine\n")

	link := filepath.Join(root, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatalf("failed to create symlink: %v", err)
	}
	t.Chdir(t.TempDir())

	before, err := os.Stat(realDir)
	if err != nil {
		t.Fatalf("failed to stat context directory: %v", err)
	}

	// The scratch archive is created inside the target even when the run is
	// pointed at the link, so the target's timestamp must be put back.
	if _, err := client.ProcessDirectory(context.Background(), link, testOrgID, map[string]bool{}, dockerignore.Source{}); err != nil {
		t.Fatalf("ProcessDirectory returned an error: %v", err)
	}

	after, err := os.Stat(realDir)
	if err != nil {
		t.Fatalf("failed to stat context directory: %v", err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Errorf("target directory mtime changed: %v then %v", before.ModTime(), after.ModTime())
	}
}

func TestProcessDirectoryIncludesNestedFilesNamedLikeScratchArchives(t *testing.T) {
	client, storage := newFakeStorage(t)

	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	nested := filepath.Join(dir, "fixtures")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("failed to create nested directory: %v", err)
	}
	writeFile(t, nested, contextTarPrefix+"sample.tar", "user fixture")
	t.Chdir(t.TempDir())

	if _, err := client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{}); err != nil {
		t.Fatalf("ProcessDirectory returned an error: %v", err)
	}

	entries := tarEntries(t, storage.uploadedArchive(t))
	nestedEntry := filepath.Join("fixtures", contextTarPrefix+"sample.tar")
	if got, found := entries[nestedEntry]; !found || got != "user fixture" {
		t.Errorf("nested file %s should be included in the context, entries = %v", nestedEntry, slices.Sorted(maps.Keys(entries)))
	}
}

func TestProcessDirectoryPreservesExistingContextTar(t *testing.T) {
	client, storage := newFakeStorage(t)

	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	writeFile(t, dir, CONTEXT_TAR_FILE_NAME, "user owned archive")

	// The command is commonly run from the context directory itself.
	t.Chdir(dir)

	if _, err := client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{}); err != nil {
		t.Fatalf("ProcessDirectory returned an error: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dir, CONTEXT_TAR_FILE_NAME))
	if err != nil {
		t.Fatalf("failed to read %s: %v", CONTEXT_TAR_FILE_NAME, err)
	}
	if string(content) != "user owned archive" {
		t.Errorf("%s content = %q, want %q", CONTEXT_TAR_FILE_NAME, content, "user owned archive")
	}

	entries := tarEntries(t, storage.uploadedArchive(t))
	if _, found := entries[CONTEXT_TAR_FILE_NAME]; found {
		t.Errorf("%s should stay excluded from the uploaded context", CONTEXT_TAR_FILE_NAME)
	}
}

func TestProcessDirectoryConcurrentRunsDoNotCollide(t *testing.T) {
	client, storage := newFakeStorage(t)

	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	writeFile(t, dir, "app.txt", "application source")
	t.Chdir(t.TempDir())

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			_, errs[index] = client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{})
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent run %d returned an error: %v", i, err)
		}
	}

	archives := storage.archives()
	if len(archives) == 0 {
		t.Fatal("expected at least one uploaded archive")
	}
	for name, archive := range archives {
		entries := tarEntries(t, archive)
		for _, want := range []string{"Dockerfile", "app.txt"} {
			if _, found := entries[want]; !found {
				t.Errorf("archive %s is missing %s", name, want)
			}
		}
		for entry := range entries {
			if isContextArchiveFile(filepath.Base(entry)) {
				t.Errorf("archive %s contains scratch archive %s", name, entry)
			}
		}
	}

	assertNoContextArchives(t, dir)
}

func TestProcessDirectoryCleansUpOnCacheHit(t *testing.T) {
	client, storage := newFakeStorage(t)

	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	workingDir := t.TempDir()
	t.Chdir(workingDir)

	primed, err := client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{})
	if err != nil {
		t.Fatalf("priming ProcessDirectory returned an error: %v", err)
	}

	uploadsBefore := storage.puts()
	existingObjects := map[string]bool{testOrgID + "/" + primed[0]: true}

	cached, err := client.ProcessDirectory(context.Background(), dir, testOrgID, existingObjects, dockerignore.Source{})
	if err != nil {
		t.Fatalf("cached ProcessDirectory returned an error: %v", err)
	}
	if cached[0] != primed[0] {
		t.Fatalf("context hash changed between runs: %s then %s", primed[0], cached[0])
	}
	if uploads := storage.puts() - uploadsBefore; uploads != 0 {
		t.Errorf("expected no uploads on a cache hit, got %d", uploads)
	}

	assertNoContextArchives(t, dir)
	assertNoContextArchives(t, workingDir)
}

func TestProcessDirectoryCleansUpOnError(t *testing.T) {
	client, storage := newFakeStorage(t)
	storage.setFailPuts(true)

	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	workingDir := t.TempDir()
	t.Chdir(workingDir)

	if _, err := client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{}); err == nil {
		t.Fatal("expected ProcessDirectory to fail when the upload fails")
	}

	assertNoContextArchives(t, dir)
	assertNoContextArchives(t, workingDir)
}

func TestProcessDirectorySkipsStaleScratchArchives(t *testing.T) {
	client, storage := newFakeStorage(t)

	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	writeFile(t, dir, contextTarPrefix+"stale.tar", "archive from an interrupted run")
	t.Chdir(t.TempDir())

	if _, err := client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{}); err != nil {
		t.Fatalf("ProcessDirectory returned an error: %v", err)
	}

	entries := tarEntries(t, storage.uploadedArchive(t))
	if _, found := entries[contextTarPrefix+"stale.tar"]; found {
		t.Errorf("stale scratch archive %s was included in the uploaded context", contextTarPrefix+"stale.tar")
	}
	if _, found := entries["Dockerfile"]; !found {
		t.Error("uploaded context is missing Dockerfile")
	}

	content, err := os.ReadFile(filepath.Join(dir, contextTarPrefix+"stale.tar"))
	if err != nil {
		t.Fatalf("failed to read stale scratch archive: %v", err)
	}
	if string(content) != "archive from an interrupted run" {
		t.Errorf("stale scratch archive content = %q, want it unchanged", content)
	}
}

func TestProcessDirectoryDoesNotWriteToWorkingDirectory(t *testing.T) {
	tests := []struct {
		name        string
		failUploads bool
	}{
		{name: "upload succeeds", failUploads: false},
		{name: "upload fails", failUploads: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, storage := newFakeStorage(t)
			storage.setFailPuts(tt.failUploads)

			dir := t.TempDir()
			writeFile(t, dir, "Dockerfile", "FROM alpine\n")
			workingDir := t.TempDir()
			t.Chdir(workingDir)

			_, err := client.ProcessDirectory(context.Background(), dir, testOrgID, map[string]bool{}, dockerignore.Source{})
			if tt.failUploads && err == nil {
				t.Fatal("expected ProcessDirectory to fail when the upload fails")
			}
			if !tt.failUploads && err != nil {
				t.Fatalf("ProcessDirectory returned an error: %v", err)
			}

			left, err := os.ReadDir(workingDir)
			if err != nil {
				t.Fatalf("failed to read working directory: %v", err)
			}
			if len(left) != 0 {
				names := make([]string, 0, len(left))
				for _, entry := range left {
					names = append(names, entry.Name())
				}
				t.Errorf("working directory should stay untouched, found %v", names)
			}
		})
	}
}

// newIgnoredContext writes a build context whose ignore rules exclude every file holding
// "EXCLUDED", next to files that are kept.
func newIgnoredContext(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	files := map[string]string{
		"Dockerfile":          "FROM alpine\n",
		".dockerignore":       "/.env\n**/*.pem\n/secrets/\n",
		".env":                "EXCLUDED env",
		"app.py":              "kept app",
		"keys/server.pem":     "EXCLUDED root key",
		"keys/readme.txt":     "kept readme",
		"secrets/a.txt":       "EXCLUDED secret",
		"secrets/deep/b.txt":  "EXCLUDED deep secret",
		"src/main.py":         "kept main",
		"src/.env":            "kept nested env",
		"src/keys/server.pem": "EXCLUDED src key",
	}
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Dir(path), filepath.Base(path), content)
	}
	return dir
}

func glob(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// uploadContext uploads paths the way a build does and returns every archived entry with its
// content, across all uploaded archives.
func uploadContext(t *testing.T, dir string, paths []string) map[string]string {
	t.Helper()

	client, storage := newFakeStorage(t)
	rules, err := dockerignore.Load(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatalf("failed to load ignore rules: %v", err)
	}
	hashes, err := client.ProcessContextPaths(context.Background(), paths, rules, testOrgID, map[string]bool{})
	if err != nil {
		t.Fatalf("ProcessContextPaths returned an error: %v", err)
	}
	archives := storage.archives()
	if len(archives) != len(hashes) {
		t.Fatalf("got %d hashes for %d uploaded archives", len(hashes), len(archives))
	}

	entries := map[string]string{}
	for name, archive := range archives {
		for entry, content := range tarEntries(t, archive) {
			entries[name+":"+entry] = content
		}
	}
	return entries
}

func assertNothingExcluded(t *testing.T, entries map[string]string) {
	t.Helper()
	for name, content := range entries {
		if strings.Contains(content, "EXCLUDED") {
			t.Errorf("archive holds an excluded file: %s", name)
		}
	}
}

func assertKept(t *testing.T, entries map[string]string, contents ...string) {
	t.Helper()
	for _, want := range contents {
		found := false
		for _, content := range entries {
			if content == want {
				found = true
			}
		}
		if !found {
			t.Errorf("archive does not hold %q", want)
		}
	}
}

func TestProcessContextPathsAppliesTheContextIgnoreFileToEverySource(t *testing.T) {
	dir := newIgnoredContext(t)
	t.Chdir(t.TempDir())

	t.Run("COPY . /app", func(t *testing.T) {
		entries := uploadContext(t, dir, []string{dir})
		assertNothingExcluded(t, entries)
		assertKept(t, entries, "kept app", "kept readme", "kept main", "kept nested env")
	})

	t.Run("COPY * /app", func(t *testing.T) {
		entries := uploadContext(t, dir, glob(t, filepath.Join(dir, "*")))
		assertNothingExcluded(t, entries)
		assertKept(t, entries, "kept app", "kept readme", "kept main")
	})

	t.Run("COPY src/ /app", func(t *testing.T) {
		entries := uploadContext(t, dir, []string{filepath.Join(dir, "src")})
		assertNothingExcluded(t, entries)
		assertKept(t, entries, "kept main", "kept nested env")
	})

	t.Run("single excluded files and directories", func(t *testing.T) {
		paths := []string{
			filepath.Join(dir, ".env"),
			filepath.Join(dir, "keys", "server.pem"),
			filepath.Join(dir, "secrets"),
			filepath.Join(dir, "secrets", "deep"),
		}
		if entries := uploadContext(t, dir, paths); len(entries) != 0 {
			t.Errorf("excluded sources were uploaded: %v", entries)
		}
	})
}

func TestProcessContextPathsAppliesTheDockerfileIgnoreFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	writeFile(t, dir, "Dockerfile.dockerignore", ".env\n")
	writeFile(t, dir, ".env", "EXCLUDED env")
	writeFile(t, dir, "app.py", "kept app")
	t.Chdir(t.TempDir())

	for _, withContextIgnore := range []bool{false, true} {
		if withContextIgnore {
			// The Dockerfile's own ignore file replaces this one.
			writeFile(t, dir, ".dockerignore", "app.py\n")
		}
		for name, paths := range map[string][]string{
			"COPY . /app": {dir},
			"COPY * /app": glob(t, filepath.Join(dir, "*")),
		} {
			entries := uploadContext(t, dir, paths)
			assertNothingExcluded(t, entries)
			assertKept(t, entries, "kept app")
			if t.Failed() {
				t.Fatalf("%s with .dockerignore present: %v", name, withContextIgnore)
			}
		}
	}
}

func TestProcessContextPathsReincludedFileBringsItsExcludedParents(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	writeFile(t, dir, ".dockerignore", "secrets\n!secrets/sub/public.txt\n")
	for name, content := range map[string]string{
		"secrets/sub/public.txt": "kept public",
		"secrets/sub/key.txt":    "EXCLUDED key",
		"secrets/other/x.txt":    "EXCLUDED other",
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Dir(path), filepath.Base(path), content)
	}
	t.Chdir(t.TempDir())

	for _, source := range []string{dir, filepath.Join(dir, "secrets")} {
		entries := uploadContext(t, dir, []string{source})
		assertNothingExcluded(t, entries)
		assertKept(t, entries, "kept public")

		names := []string{}
		for name := range entries {
			_, entry, _ := strings.Cut(name, ":")
			names = append(names, filepath.ToSlash(entry))
		}
		slices.Sort(names)
		want := []string{".", ".dockerignore", "Dockerfile", "secrets", "secrets/sub", "secrets/sub/public.txt"}
		if source != dir {
			want = []string{".", "sub", "sub/public.txt"}
		}
		if !slices.Equal(names, want) {
			t.Errorf("source %s: archive entries %v, want %v", source, names, want)
		}
	}
}

func TestProcessContextPathsMatchesSourcesBehindLinkedDirectories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}

	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	writeFile(t, dir, ".dockerignore", ".env\n*.pem\ncreds/\n**/secrets\n")
	writeFile(t, dir, ".env", "EXCLUDED env")
	writeFile(t, dir, "prod.pem", "EXCLUDED pem")
	writeFile(t, dir, "app.py", "kept app")
	for _, sub := range []string{"creds", "secrets", filepath.Join("services", "foo")} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(dir, "creds"), "key.txt", "EXCLUDED creds")
	writeFile(t, filepath.Join(dir, "secrets"), "token.txt", "EXCLUDED token")
	for link, target := range map[string]string{
		"alias_root":          ".",
		"alias_sec":           "secrets",
		"env_link":            ".env",
		"services/foo/assets": "../..",
	} {
		if err := os.Symlink(target, filepath.Join(dir, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(t.TempDir())

	sources := map[string][]string{
		"COPY alias_root/.env":             {filepath.Join(dir, "alias_root", ".env")},
		"COPY alias_root/prod.pem":         {filepath.Join(dir, "alias_root", "prod.pem")},
		"COPY alias_root/creds":            {filepath.Join(dir, "alias_root", "creds")},
		"COPY alias_root/.*":               glob(t, filepath.Join(dir, "alias_root", ".*")),
		"COPY alias_sec/token.txt":         {filepath.Join(dir, "alias_sec", "token.txt")},
		"COPY services/foo/assets/*":       glob(t, filepath.Join(dir, "services", "foo", "assets", "*")),
		"COPY env_link":                    {filepath.Join(dir, "env_link")},
		"COPY alias_sec (link source)":     {filepath.Join(dir, "alias_sec")},
		"COPY . (links stay link entries)": {dir},
	}
	for name, paths := range sources {
		t.Run(name, func(t *testing.T) {
			assertNothingExcluded(t, uploadContext(t, dir, paths))
		})
	}

	entries := uploadContext(t, dir, glob(t, filepath.Join(dir, "services", "foo", "assets", "*")))
	assertKept(t, entries, "kept app")
}

func TestProcessContextPathsFiltersAnOutsideDirectoryWithItsOwnIgnoreFile(t *testing.T) {
	root := t.TempDir()
	contextDir := filepath.Join(root, "ctx")
	shared := filepath.Join(root, "shared")
	for _, dir := range []string{contextDir, shared} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, contextDir, "Dockerfile", "FROM alpine\n")
	writeFile(t, contextDir, ".dockerignore", "lib.py\n")
	writeFile(t, shared, ".dockerignore", "**/*.pem\n")
	writeFile(t, shared, "lib.py", "kept lib")
	writeFile(t, shared, "server.pem", "EXCLUDED shared key")
	t.Chdir(t.TempDir())

	entries := uploadContext(t, contextDir, []string{shared})
	assertNothingExcluded(t, entries)
	assertKept(t, entries, "kept lib")
}

func TestProcessContextPathsSkipsADirectoryWithNothingReincluded(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "Dockerfile", "FROM alpine\n")
	writeFile(t, dir, ".dockerignore", "secrets\n!secrets/public.txt\n")
	if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "secrets"), "key.txt", "EXCLUDED key")
	t.Chdir(t.TempDir())

	if entries := uploadContext(t, dir, []string{filepath.Join(dir, "secrets")}); len(entries) != 0 {
		t.Errorf("a directory with every entry excluded was uploaded: %v", entries)
	}
}
