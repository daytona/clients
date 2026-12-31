// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// contextStore is an S3 endpoint that holds no objects and keeps the last object written.
type contextStore struct {
	mu     sync.Mutex
	object []byte
	puts   int
}

func newContextStore(t *testing.T) (*contextStore, *objectStorage) {
	t.Helper()
	store := &contextStore{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.Method {
		case http.MethodGet:
			writeXML(w, `<ListBucketResult><Name>test</Name><KeyCount>0</KeyCount></ListBucketResult>`)
		case http.MethodPut:
			store.mu.Lock()
			store.object = body
			store.puts++
			store.mu.Unlock()
			w.Header().Set("ETag", `"etag"`)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(server.Close)
	return store, storageForServer(server)
}

func (s *contextStore) names(t *testing.T) []string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	return tarNames(t, s.object)
}

func tarNames(t *testing.T, archive []byte) []string {
	t.Helper()
	names := []string{}
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return names
		}
		require.NoError(t, err)
		names = append(names, header.Name)
	}
}

func makeBuildContext(t *testing.T) string {
	t.Helper()
	contextDir := filepath.Join(t.TempDir(), "env")
	writeTestFile(t, filepath.Join(contextDir, ".venv", "bin", "python3"), "host interpreter")
	writeTestFile(t, filepath.Join(contextDir, "src", "app.py"), "print(1)")
	writeTestFile(t, filepath.Join(contextDir, "debug.log"), "log")
	return contextDir
}

func TestUploadContextLeavesExcludedEntriesOut(t *testing.T) {
	store, storage := newContextStore(t)
	contextDir := makeBuildContext(t)
	dockerignorePath := filepath.Join(contextDir, ".dockerignore")
	writeTestFile(t, dockerignorePath, ".venv/\n*.log\n")

	_, err := storage.uploadContext(context.Background(), contextDir, "org-1", "env", dockerignorePath)

	require.NoError(t, err)
	assert.Equal(t, []string{"env", "env/.dockerignore", "env/src", "env/src/app.py"}, store.names(t))
}

func TestUploadContextWithoutRulesIsUnchanged(t *testing.T) {
	contextDir := makeBuildContext(t)
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), "# only a comment\n\n")
	require.NoError(t, os.Mkdir(filepath.Join(contextDir, "empty"), 0o755))

	upload := func(dockerignorePath string) (string, []byte) {
		store, storage := newContextStore(t)
		var hash string
		var err error
		if dockerignorePath == "-" {
			hash, err = storage.Upload(context.Background(), contextDir, "org-1", "env")
		} else {
			hash, err = storage.uploadContext(context.Background(), contextDir, "org-1", "env", dockerignorePath)
		}
		require.NoError(t, err)
		return hash, store.object
	}

	legacyHash, legacyArchive := upload("-")
	for _, dockerignorePath := range []string{"", filepath.Join(contextDir, ".dockerignore"), filepath.Join(contextDir, "missing")} {
		hash, archive := upload(dockerignorePath)
		assert.Equal(t, legacyHash, hash, dockerignorePath)
		assert.Equal(t, legacyArchive, archive, dockerignorePath)
	}
}

func TestFilteredArchiveMatchesUnfilteredWhenNothingIsExcluded(t *testing.T) {
	contextDir := makeBuildContext(t)
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), "nothing-matches-this\n")
	ignore, err := loadDockerignore(filepath.Join(contextDir, ".dockerignore"))
	require.NoError(t, err)
	require.NotNil(t, ignore)
	info, err := os.Stat(contextDir)
	require.NoError(t, err)

	for _, base := range []string{"env", "env/", "."} {
		var unfiltered, filtered bytes.Buffer
		require.NoError(t, writeTarArchive(&unfiltered, contextDir, info, base))
		entries, err := ignore.contextEntries(contextDir, base)
		require.NoError(t, err)
		require.NoError(t, writeContextEntries(&filtered, entries))

		assert.Equal(t, tarNames(t, unfiltered.Bytes()), tarNames(t, filtered.Bytes()), base)
		assert.Equal(t, unfiltered.Bytes(), filtered.Bytes(), base)
	}
}

func TestIgnoredFilesDoNotChangeTheContextHash(t *testing.T) {
	_, storage := newContextStore(t)
	contextDir := makeBuildContext(t)
	dockerignorePath := filepath.Join(contextDir, ".dockerignore")
	writeTestFile(t, dockerignorePath, ".venv\n*.log\n")
	contextHash := func() string {
		hash, err := storage.uploadContext(context.Background(), contextDir, "org-1", "env", dockerignorePath)
		require.NoError(t, err)
		return hash
	}

	first := contextHash()
	legacy, err := storage.computeHashForPath(contextDir, "env")
	require.NoError(t, err)
	assert.NotEqual(t, legacy, first)

	writeTestFile(t, filepath.Join(contextDir, ".venv", "bin", "python3"), "another interpreter")
	writeTestFile(t, filepath.Join(contextDir, "more.log"), "noise")
	assert.Equal(t, first, contextHash())

	writeTestFile(t, filepath.Join(contextDir, "src", "app.py"), "print(2)")
	assert.NotEqual(t, first, contextHash())
}

func TestContextHashFollowsTheDirectoriesTheArchiveKeeps(t *testing.T) {
	_, storage := newContextStore(t)
	contextDir := filepath.Join(t.TempDir(), "env")
	dockerignorePath := filepath.Join(contextDir, ".dockerignore")
	writeTestFile(t, dockerignorePath, "*.log\n")

	first, err := storage.uploadContext(context.Background(), contextDir, "org-1", "env", dockerignorePath)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(contextDir, "logs"), 0o755))
	second, err := storage.uploadContext(context.Background(), contextDir, "org-1", "env", dockerignorePath)
	require.NoError(t, err)

	assert.NotEqual(t, first, second)
}

func TestContextHashCoversExactlyTheArchivedNames(t *testing.T) {
	contextDir := makeBuildContext(t)
	// Contents that look like hash headers must not be read as names.
	writeTestFile(t, filepath.Join(contextDir, "src", "tricky.bin"), "f\x00fake\x003\x00d\x00")
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), "*.log\n")
	ignore, err := loadDockerignore(filepath.Join(contextDir, ".dockerignore"))
	require.NoError(t, err)

	for _, base := range []string{"", ".", "env", "env/"} {
		entries, err := ignore.contextEntries(contextDir, base)
		require.NoError(t, err)
		var archive bytes.Buffer
		require.NoError(t, writeContextEntries(&archive, entries))

		hashed := &recordingHash{}
		for _, entry := range entries {
			require.NoError(t, hashContextEntry(hashed, entry))
		}

		require.NotEmpty(t, hashed.names)
		assert.Equal(t, tarNames(t, archive.Bytes()), hashed.names, base)
	}
}

func TestUploadContextOfAnExcludedSourceIsEmpty(t *testing.T) {
	store, storage := newContextStore(t)
	contextDir := makeBuildContext(t)
	dockerignorePath := filepath.Join(contextDir, ".dockerignore")
	writeTestFile(t, dockerignorePath, ".venv\n*.log\n")

	for source, base := range map[string]string{
		filepath.Join(contextDir, ".venv"):     ".venv",
		filepath.Join(contextDir, "debug.log"): "debug.log",
	} {
		hash, err := storage.uploadContext(context.Background(), source, "org-1", base, dockerignorePath)

		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("%x", md5.Sum([]byte(base))), hash)
		assert.Empty(t, store.names(t))
	}
}

func TestUploadContextFailsOnAPatternDockerRejects(t *testing.T) {
	store, storage := newContextStore(t)
	contextDir := makeBuildContext(t)
	dockerignorePath := filepath.Join(contextDir, ".dockerignore")
	writeTestFile(t, dockerignorePath, "*.log\n[\n")

	_, err := storage.uploadContext(context.Background(), contextDir, "org-1", "env", dockerignorePath)

	require.Error(t, err)
	assert.Contains(t, err.Error(), ".dockerignore:2: invalid pattern")
	assert.Zero(t, store.puts)
}

func TestFilteredArchiveStoresSymlinksAsLinks(t *testing.T) {
	contextDir := filepath.Join(t.TempDir(), "env")
	writeTestFile(t, filepath.Join(contextDir, "target.txt"), "target")
	if err := os.Symlink("target.txt", filepath.Join(contextDir, "link.txt")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), "*.log\n")
	ignore, err := loadDockerignore(filepath.Join(contextDir, ".dockerignore"))
	require.NoError(t, err)
	entries, err := ignore.contextEntries(contextDir, "env")
	require.NoError(t, err)

	var archive bytes.Buffer
	require.NoError(t, writeContextEntries(&archive, entries))

	reader := tar.NewReader(&archive)
	for {
		header, err := reader.Next()
		require.NoError(t, err)
		if header.Name == "env/link.txt" {
			assert.Equal(t, byte(tar.TypeSymlink), header.Typeflag)
			assert.Equal(t, "target.txt", header.Linkname)
			return
		}
	}
}

// recordingHash records the entry names hashContextEntry writes. It reads each header, and skips
// the file contents that follow an "f" header by their size, so contents are never read as names.
type recordingHash struct {
	names   []string
	skip    int64
	partial []byte
}

func (h *recordingHash) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if h.skip > 0 {
			step := int64(len(p))
			if step > h.skip {
				step = h.skip
			}
			h.skip -= step
			p = p[step:]
			continue
		}
		h.partial = append(h.partial, p...)
		p = nil
		fields := bytes.Split(h.partial, []byte{0})
		kind := string(fields[0])
		complete := (kind == "d" && len(fields) >= 3) || ((kind == "f" || kind == "l") && len(fields) >= 4)
		if !complete {
			continue
		}
		h.names = append(h.names, string(fields[1]))
		headerLength := 0
		parts := 3
		if kind == "d" {
			parts = 2
		}
		for _, field := range fields[:parts] {
			headerLength += len(field) + 1
		}
		if kind == "f" {
			size, err := strconv.ParseInt(string(fields[2]), 10, 64)
			if err != nil {
				return 0, err
			}
			h.skip = size
		}
		p = h.partial[headerLength:]
		h.partial = nil
	}
	return n, nil
}

func (h *recordingHash) Sum(b []byte) []byte { return b }
func (h *recordingHash) Reset()              { h.names = nil }
func (h *recordingHash) Size() int           { return 0 }
func (h *recordingHash) BlockSize() int      { return 1 }
