// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package common

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// newBuildContext returns a context directory containing src/file.txt and
// note.txt, alongside a sibling directory holding outside.txt and outside.conf.
func newBuildContext(t *testing.T) (contextDir string, siblingDir string) {
	t.Helper()

	root := t.TempDir()
	contextDir = filepath.Join(root, "context")
	siblingDir = filepath.Join(root, "sibling")

	if err := os.MkdirAll(filepath.Join(contextDir, "src"), 0o755); err != nil {
		t.Fatalf("failed to create context directory: %v", err)
	}
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatalf("failed to create sibling directory: %v", err)
	}

	files := map[string]string{
		filepath.Join(contextDir, "src", "file.txt"): "context file",
		filepath.Join(contextDir, "note.txt"):        "context note",
		filepath.Join(siblingDir, "outside.txt"):     "outside file",
		filepath.Join(siblingDir, "outside.conf"):    "outside config",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("failed to write %s: %v", path, err)
		}
	}

	return contextDir, siblingDir
}

func TestParseDockerfileResolvesSourcesInsideContext(t *testing.T) {
	contextDir, _ := newBuildContext(t)

	tests := []struct {
		name       string
		dockerfile string
		want       []string
	}{
		{
			name:       "dot prefixed directory",
			dockerfile: "FROM alpine\nCOPY ./src /app/src\n",
			want:       []string{filepath.Join(contextDir, "src")},
		},
		{
			name:       "nested file",
			dockerfile: "FROM alpine\nCOPY src/file.txt /app/file.txt\n",
			want:       []string{filepath.Join(contextDir, "src", "file.txt")},
		},
		{
			name:       "glob inside the context",
			dockerfile: "FROM alpine\nCOPY *.txt /app/\n",
			want:       []string{filepath.Join(contextDir, "note.txt")},
		},
		{
			name:       "whole context",
			dockerfile: "FROM alpine\nCOPY . /app\n",
			want:       []string{contextDir},
		},
		{
			name:       "absolute path is read relative to the context root",
			dockerfile: "FROM alpine\nCOPY /src/file.txt /app/file.txt\n",
			want:       []string{filepath.Join(contextDir, "src", "file.txt")},
		},
		{
			name:       "absolute path behind a chown flag",
			dockerfile: "FROM alpine\nCOPY --chown=1:1 /note.txt /app/note.txt\n",
			want:       []string{filepath.Join(contextDir, "note.txt")},
		},
		{
			name:       "parent navigation is stripped",
			dockerfile: "FROM alpine\nCOPY ../note.txt /app/note.txt\n",
			want:       []string{filepath.Join(contextDir, "note.txt")},
		},
		{
			name:       "ADD parent navigation is stripped",
			dockerfile: "FROM alpine\nADD ../../src/file.txt /app/file.txt\n",
			want:       []string{filepath.Join(contextDir, "src", "file.txt")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sources, err := parseDockerfileForSources(tt.dockerfile, contextDir)
			if err != nil {
				t.Fatalf("parseDockerfileForSources returned an error: %v", err)
			}
			if !slices.Equal(sources, tt.want) {
				t.Errorf("sources = %v, want %v", sources, tt.want)
			}
		})
	}
}

func TestParseDockerfileDoesNotReachOutsideContext(t *testing.T) {
	contextDir, siblingDir := newBuildContext(t)

	tests := []struct {
		name       string
		dockerfile string
	}{
		{
			name:       "absolute host path",
			dockerfile: "FROM alpine\nCOPY " + filepath.Join(siblingDir, "outside.txt") + " /app/outside.txt\n",
		},
		{
			name:       "relative path above the context",
			dockerfile: "FROM alpine\nCOPY ../sibling/outside.txt /app/outside.txt\n",
		},
		{
			name:       "glob above the context",
			dockerfile: "FROM alpine\nCOPY ../sibling/*.conf /app/\n",
		},
		{
			name:       "ADD with a relative path above the context",
			dockerfile: "FROM alpine\nADD ../sibling/outside.txt /app/outside.txt\n",
		},
		{
			name:       "absolute host path behind a chown flag",
			dockerfile: "FROM alpine\nCOPY --chown=1:1 " + filepath.Join(siblingDir, "outside.txt") + " /app/outside.txt\n",
		},
	}

	// The outside files exist and are named by every Dockerfile below, so an
	// empty result means resolution genuinely never reached them.
	for _, path := range []string{
		filepath.Join(siblingDir, "outside.txt"),
		filepath.Join(siblingDir, "outside.conf"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("fixture %s should exist: %v", path, err)
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sources, err := parseDockerfileForSources(tt.dockerfile, contextDir)
			if err != nil {
				t.Fatalf("parseDockerfileForSources returned an error: %v", err)
			}
			if len(sources) != 0 {
				t.Fatalf("expected the source to resolve to nothing inside the context, got %v", sources)
			}
		})
	}
}

func TestParseDockerfileClampsOutsideSourcesIntoContext(t *testing.T) {
	contextDir, _ := newBuildContext(t)

	// Same base name inside the context as in the sibling directory, so the
	// resolved path proves which one was selected.
	if err := os.WriteFile(filepath.Join(contextDir, "outside.txt"), []byte("in context"), 0o644); err != nil {
		t.Fatalf("failed to write fixture: %v", err)
	}

	tests := []struct {
		name       string
		dockerfile string
	}{
		{name: "parent relative", dockerfile: "FROM alpine\nCOPY ../outside.txt /app/outside.txt\n"},
		{name: "repeated parent relative", dockerfile: "FROM alpine\nADD ../../../outside.txt /app/outside.txt\n"},
		{name: "absolute", dockerfile: "FROM alpine\nCOPY /outside.txt /app/outside.txt\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sources, err := parseDockerfileForSources(tt.dockerfile, contextDir)
			if err != nil {
				t.Fatalf("parseDockerfileForSources returned an error: %v", err)
			}
			want := []string{filepath.Join(contextDir, "outside.txt")}
			if !slices.Equal(sources, want) {
				t.Errorf("sources = %v, want %v", sources, want)
			}
		})
	}
}

func TestParseDockerfileRejectsSymlinkedSourcesOutsideContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}

	contextDir, siblingDir := newBuildContext(t)

	links := map[string]string{
		filepath.Join(contextDir, "leak.txt"): filepath.Join(siblingDir, "outside.txt"),
		filepath.Join(contextDir, "leakdir"):  siblingDir,
	}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("failed to create symlink %s: %v", link, err)
		}
	}

	tests := []struct {
		name       string
		dockerfile string
		wantInErr  string
	}{
		{
			name:       "symlinked file",
			dockerfile: "FROM alpine\nCOPY leak.txt /app/leak.txt\n",
			wantInErr:  "leak.txt",
		},
		{
			name:       "file through a symlinked directory",
			dockerfile: "FROM alpine\nCOPY leakdir/outside.txt /app/outside.txt\n",
			wantInErr:  "leakdir/outside.txt",
		},
		{
			name:       "glob through a symlinked directory",
			dockerfile: "FROM alpine\nCOPY leakdir/*.conf /app/\n",
			wantInErr:  "leakdir/*.conf",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sources, err := parseDockerfileForSources(tt.dockerfile, contextDir)
			if err == nil {
				t.Fatalf("expected an error, got sources %v", sources)
			}
			if !strings.Contains(err.Error(), "forbidden path outside the build context") {
				t.Errorf("error = %q, want it to mention the build context", err)
			}
			if !strings.Contains(err.Error(), tt.wantInErr) {
				t.Errorf("error = %q, want it to name %q", err, tt.wantInErr)
			}
		})
	}
}

func TestParseDockerfileAllowsSymlinksInsideContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}

	contextDir, _ := newBuildContext(t)

	link := filepath.Join(contextDir, "alias.txt")
	if err := os.Symlink(filepath.Join(contextDir, "note.txt"), link); err != nil {
		t.Fatalf("failed to create symlink: %v", err)
	}

	sources, err := parseDockerfileForSources("FROM alpine\nCOPY alias.txt /app/alias.txt\n", contextDir)
	if err != nil {
		t.Fatalf("parseDockerfileForSources returned an error: %v", err)
	}
	if !slices.Equal(sources, []string{link}) {
		t.Errorf("sources = %v, want %v", sources, []string{link})
	}
}

func TestReadDockerfileRejectsADockerfileOutsideItsDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}

	targets := map[string]func(siblingDir string) string{
		"relative link": func(string) string { return filepath.Join("..", "sibling", "outside.txt") },
		"absolute link": func(siblingDir string) string { return filepath.Join(siblingDir, "outside.txt") },
	}
	for name, target := range targets {
		t.Run(name, func(t *testing.T) {
			contextDir, siblingDir := newBuildContext(t)
			dockerfile := filepath.Join(contextDir, "Dockerfile")
			if err := os.Symlink(target(siblingDir), dockerfile); err != nil {
				t.Fatalf("failed to create symlink: %v", err)
			}

			_, content, err := readDockerfile(dockerfile)
			if err == nil {
				t.Fatalf("expected an error, got content %q", content)
			}
			if !strings.Contains(err.Error(), "forbidden path outside the build context") {
				t.Errorf("error = %q, want it to mention the build context", err)
			}

			buildInfo, err := GetCreateBuildInfoDto(t.Context(), dockerfile, nil)
			if err == nil || !strings.Contains(err.Error(), "forbidden path outside the build context") {
				t.Fatalf("GetCreateBuildInfoDto = %v, %v; want the build context error", buildInfo, err)
			}
		})
	}
}

func TestReadDockerfileAcceptsADockerfileInsideItsDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}

	contextDir, _ := newBuildContext(t)
	if err := os.WriteFile(filepath.Join(contextDir, "build.Dockerfile"), []byte("FROM alpine\n"), 0o644); err != nil {
		t.Fatalf("failed to write Dockerfile: %v", err)
	}
	if err := os.Symlink("build.Dockerfile", filepath.Join(contextDir, "Dockerfile")); err != nil {
		t.Fatalf("failed to create symlink: %v", err)
	}
	contextLink := filepath.Join(filepath.Dir(contextDir), "context-link")
	if err := os.Symlink(contextDir, contextLink); err != nil {
		t.Fatalf("failed to create symlink: %v", err)
	}

	for _, dockerfile := range []string{
		filepath.Join(contextDir, "build.Dockerfile"),
		filepath.Join(contextDir, "Dockerfile"),
		filepath.Join(contextLink, "Dockerfile"),
	} {
		dir, content, err := readDockerfile(dockerfile)
		if err != nil {
			t.Fatalf("readDockerfile(%s) returned an error: %v", dockerfile, err)
		}
		if string(content) != "FROM alpine\n" || dir != filepath.Dir(dockerfile) {
			t.Errorf("readDockerfile(%s) = %q, %q", dockerfile, dir, content)
		}
	}
}

func TestParseDockerfileAcceptsLinksThatSpellTheContextInAnotherCase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}
	base := t.TempDir()
	if dir := os.Getenv("CASE_INSENSITIVE_TEST_DIR"); dir != "" {
		scratch, err := os.MkdirTemp(dir, "build-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(scratch) })
		base = scratch
	}
	contextDir := filepath.Join(base, "Proj")
	if err := os.MkdirAll(filepath.Join(contextDir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contextDir, "secrets", "token.txt"), []byte("token"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "PROJ")); err != nil {
		t.Skip("no case-insensitive directory available")
	}
	if err := os.Symlink("../PROJ/secrets", filepath.Join(contextDir, "rel_upper")); err != nil {
		t.Fatal(err)
	}

	for _, written := range []string{"Proj", "proj"} {
		sources, err := parseDockerfileForSources("FROM alpine\nCOPY rel_upper/token.txt /app/\n", filepath.Join(base, written))
		if err != nil || len(sources) != 1 {
			t.Errorf("context %s: sources %v, error %v", written, sources, err)
		}
	}
}
