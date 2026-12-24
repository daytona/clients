// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/daytona/clients/sdk-go/pkg/options"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// .dockerignore rules apply to a COPY source reached through a linked directory: a source is
// matched by its path with the links in its parent directories resolved, as well as by the path
// it is written with, and left out of the archive and the hash when either is excluded. A link
// that is itself the source, or an entry of a walked directory, stays a link.

const excludedMarker = "EXCLUDED-MARKER"

func requireSymlinks(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}
}

func symlinkTo(t *testing.T, target, link string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o755))
	require.NoError(t, os.Symlink(target, link))
}

// linkIssueTree holds excluded files, kept files and the links alias_root -> . and
// alias_sec -> secrets.
func linkIssueTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	contextDir := filepath.Join(root, "ctx")
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), ".env\n.git\n*.pem\ncreds/\n**/secrets\n")
	writeTestFile(t, filepath.Join(contextDir, ".env"), excludedMarker+" env")
	writeTestFile(t, filepath.Join(contextDir, "prod.pem"), excludedMarker+" pem")
	writeTestFile(t, filepath.Join(contextDir, "creds", "key.txt"), excludedMarker+" creds")
	writeTestFile(t, filepath.Join(contextDir, ".git", "config"), excludedMarker+" git")
	writeTestFile(t, filepath.Join(contextDir, "secrets", "token.txt"), excludedMarker+" token")
	writeTestFile(t, filepath.Join(contextDir, "app.py"), "kept app")
	writeTestFile(t, filepath.Join(contextDir, ".kept"), "kept dotfile")
	symlinkTo(t, ".", filepath.Join(contextDir, "alias_root"))
	symlinkTo(t, "secrets", filepath.Join(contextDir, "alias_sec"))
	writeTestFile(t, filepath.Join(root, "outside", "x.txt"), "outside")
	symlinkTo(t, "../outside", filepath.Join(contextDir, "alias_out"))
	return contextDir
}

// linkGlobTree has a subdirectory services/foo/assets that is a link to the context root, or a
// plain one.
func linkGlobTree(t *testing.T, rules string, linked bool) string {
	t.Helper()
	contextDir := filepath.Join(t.TempDir(), "ctx")
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), rules)
	writeTestFile(t, filepath.Join(contextDir, "prod.pem"), excludedMarker+" pem")
	writeTestFile(t, filepath.Join(contextDir, "creds", "key.txt"), excludedMarker+" creds")
	writeTestFile(t, filepath.Join(contextDir, "app.py"), "kept app")
	if linked {
		symlinkTo(t, "../..", filepath.Join(contextDir, "services", "foo", "assets"))
	} else {
		writeTestFile(t, filepath.Join(contextDir, "services", "foo", "assets", "logo.svg"), "kept logo")
	}
	return contextDir
}

type builtContext struct {
	names  []string
	files  map[string]string
	links  []string
	hashes []string
}

func (b builtContext) leaked() []string {
	leaked := []string{}
	for name, content := range b.files {
		if strings.Contains(content, excludedMarker) {
			leaked = append(leaked, name)
		}
	}
	return leaked
}

func (b builtContext) holds(content string) bool {
	for _, held := range b.files {
		if held == content {
			return true
		}
	}
	return false
}

// buildLinkedSource archives and hashes every context source of FromDockerfilePath for a
// Dockerfile copying source, as a snapshot build uploads it.
func buildLinkedSource(t *testing.T, contextDir, source string, strict bool) builtContext {
	t.Helper()
	dockerfile := filepath.Join(contextDir, "Dockerfile")
	writeTestFile(t, dockerfile, "FROM alpine\nCOPY "+source+" /app/\n")
	var opts []func(*options.FromDockerfilePath)
	if strict {
		opts = append(opts, options.WithStrictContext())
	}
	image, err := FromDockerfilePath(dockerfile, opts...)
	require.NoError(t, err)

	built := builtContext{files: map[string]string{}}
	for _, c := range image.Contexts() {
		store, storage := newContextStore(t)
		hash, err := storage.uploadContext(context.Background(), c.SourcePath, "org-1", c.ArchivePath, c.DockerignorePath)
		require.NoError(t, err)
		built.hashes = append(built.hashes, hash)
		reader := tar.NewReader(bytes.NewReader(store.object))
		for {
			header, err := reader.Next()
			if err == io.EOF {
				break
			}
			require.NoError(t, err)
			built.names = append(built.names, header.Name)
			switch header.Typeflag {
			case tar.TypeSymlink:
				built.links = append(built.links, strings.TrimSuffix(header.Name, "/"))
			case tar.TypeReg:
				content, err := io.ReadAll(reader)
				require.NoError(t, err)
				built.files[header.Name] = string(content)
			}
		}
	}
	return built
}

func TestSourceThroughALinkedDirectoryIsMatchedByItsResolvedPath(t *testing.T) {
	requireSymlinks(t)
	for _, strict := range []bool{false, true} {
		for _, source := range []string{
			"alias_root/.env", "alias_root/prod.pem", "alias_root/creds", "alias_root/.git", "alias_root/.*",
			"alias_sec/token.txt",
		} {
			built := buildLinkedSource(t, linkIssueTree(t), source, strict)
			assert.Empty(t, built.leaked(), "source %s, strict %v", source, strict)
		}
	}
}

func TestExcludedSourceThroughALinkIsNotHashed(t *testing.T) {
	requireSymlinks(t)
	for _, strict := range []bool{false, true} {
		contextDir := linkIssueTree(t)
		before := buildLinkedSource(t, contextDir, "alias_root/.env", strict).hashes

		writeTestFile(t, filepath.Join(contextDir, ".env"), excludedMarker+" changed")

		assert.Equal(t, before, buildLinkedSource(t, contextDir, "alias_root/.env", strict).hashes, "strict %v", strict)
	}
}

func TestKeptFilesThroughALinkAreUnchanged(t *testing.T) {
	requireSymlinks(t)
	for _, strict := range []bool{false, true} {
		contextDir := linkIssueTree(t)

		built := buildLinkedSource(t, contextDir, "alias_root/app.py", strict)
		assert.Equal(t, map[string]string{"alias_root/app.py": "kept app"}, built.files)
		built = buildLinkedSource(t, contextDir, "alias_root/.*", strict)
		assert.Empty(t, built.leaked())
		assert.True(t, built.holds("kept dotfile"))
	}
}

func TestDirectCopyOfAnExcludedPathArchivesNothing(t *testing.T) {
	requireSymlinks(t)
	for _, strict := range []bool{false, true} {
		for _, source := range []string{".env", "prod.pem", "creds", ".git", "secrets/token.txt"} {
			built := buildLinkedSource(t, linkIssueTree(t), source, strict)
			assert.Empty(t, built.names, "source %s, strict %v", source, strict)
		}
	}
}

func TestLinksStayLinkEntries(t *testing.T) {
	requireSymlinks(t)
	for _, strict := range []bool{false, true} {
		for source, want := range map[string][]string{
			".":          {"alias_root", "alias_sec"},
			"alias_root": {"alias_root"},
			"alias_sec/": {"alias_sec"},
		} {
			built := buildLinkedSource(t, linkIssueTree(t), source, strict)
			assert.Empty(t, built.leaked(), "source %s", source)
			for _, link := range want {
				found := false
				for _, name := range built.links {
					found = found || strings.HasSuffix(name, link)
				}
				assert.True(t, found, "source %s: no link entry %s in %v", source, link, built.links)
			}
		}
	}
}

func TestSourceResolvingOutsideTheContextIsRefusedWhenStrict(t *testing.T) {
	requireSymlinks(t)
	contextDir := linkIssueTree(t)
	dockerfile := filepath.Join(contextDir, "Dockerfile")
	writeTestFile(t, dockerfile, "FROM alpine\nCOPY alias_out/x.txt /app/\n")

	_, err := FromDockerfilePath(dockerfile, options.WithStrictContext())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside the build context")
}

func TestWorkspaceLinkIsMatchedByEitherName(t *testing.T) {
	requireSymlinks(t)
	for _, rules := range []string{"packages/app/.env\n", "packages/*/.env\n", "node_modules\n", "**/.env\n"} {
		contextDir := filepath.Join(t.TempDir(), "ctx")
		writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), rules)
		writeTestFile(t, filepath.Join(contextDir, "packages", "app", ".env"), excludedMarker+" env")
		writeTestFile(t, filepath.Join(contextDir, "packages", "app", "index.js"), "kept index")
		symlinkTo(t, "../packages/app", filepath.Join(contextDir, "node_modules", "app"))

		for _, strict := range []bool{false, true} {
			built := buildLinkedSource(t, contextDir, "node_modules/app/.env", strict)
			assert.Empty(t, built.leaked(), "rules %q", rules)
		}
		assert.True(t, buildLinkedSource(t, contextDir, "packages/app/index.js", false).holds("kept index"))
	}
}

func TestGlobBelowADirectoryLinkedToTheRoot(t *testing.T) {
	requireSymlinks(t)
	cases := []struct {
		name, rules string
		linked      bool
		source      string
	}{
		{"G0", "*.pem\ncreds/\n", false, "services/foo/assets/*"},
		{"G1", "*.pem\ncreds/\n", true, "services/foo/assets/*"},
		{"G2", "**/*.pem\n**/creds\n", true, "services/foo/assets/*"},
		{"G3", "*.pem\ncreds/\n", true, "services/foo/assets"},
		{"G4", "*.pem\ncreds/\n", true, "services/foo/"},
	}
	for _, strict := range []bool{false, true} {
		for _, tc := range cases {
			built := buildLinkedSource(t, linkGlobTree(t, tc.rules, tc.linked), tc.source, strict)
			assert.Empty(t, built.leaked(), tc.name)
			if tc.name == "G3" || tc.name == "G4" {
				assert.NotEmpty(t, built.links, tc.name)
			}
			if tc.name == "G1" || tc.name == "G2" {
				assert.True(t, built.holds("kept app"), tc.name)
			}
			if tc.name == "G0" {
				assert.True(t, built.holds("kept logo"), tc.name)
			}
		}
	}
}

func TestRelativeKeepsAContextReachedThroughALink(t *testing.T) {
	requireSymlinks(t)
	root := t.TempDir()
	real := filepath.Join(root, "real")
	writeTestFile(t, filepath.Join(real, ".dockerignore"), ".env\n")
	writeTestFile(t, filepath.Join(real, ".env"), "env")
	linked := filepath.Join(root, "linked")
	symlinkTo(t, real, linked)
	ignore, err := loadDockerignore(filepath.Join(linked, ".dockerignore"))
	require.NoError(t, err)

	for path, want := range map[string]string{linked: ".", filepath.Join(linked, ".env"): ".env"} {
		relative, inside := ignore.relative(path)
		assert.True(t, inside, path)
		assert.Equal(t, want, relative, path)
	}
}

// caseInsensitiveDir returns a directory whose entries are found in any case: the temp directory
// on macOS and Windows, or one under CASE_INSENSITIVE_TEST_DIR (for example a tmpfs mounted with
// casefold). It skips the test when there is none.
func caseInsensitiveDir(t *testing.T) string {
	t.Helper()
	candidates := []string{t.TempDir()}
	if base := os.Getenv("CASE_INSENSITIVE_TEST_DIR"); base != "" {
		scratch, err := os.MkdirTemp(base, "go-")
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(scratch) })
		candidates = append([]string{scratch}, candidates...)
	}
	for _, dir := range candidates {
		writeTestFile(t, filepath.Join(dir, "probe"), "")
		_, err := os.Stat(filepath.Join(dir, "PROBE"))
		require.NoError(t, os.Remove(filepath.Join(dir, "probe")))
		if err == nil {
			return dir
		}
	}
	t.Skip("no case-insensitive directory available")
	return ""
}

func TestSourceWrittenInAnotherCaseIsMatchedByItsOnDiskName(t *testing.T) {
	contextDir := filepath.Join(caseInsensitiveDir(t), "ctx")
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), ".env\nsecrets/\n")
	writeTestFile(t, filepath.Join(contextDir, ".env"), excludedMarker+" env")
	writeTestFile(t, filepath.Join(contextDir, "secrets", "token.txt"), excludedMarker+" token")

	for _, strict := range []bool{false, true} {
		for _, source := range []string{".ENV", "SECRETS/token.txt", "SECRETS", "Secrets/Token.txt"} {
			built := buildLinkedSource(t, contextDir, source, strict)
			assert.Empty(t, built.names, "source %s, strict %v", source, strict)
		}
	}
}

func TestLinkThatSpellsTheContextInAnotherCaseIsMatchedInsideIt(t *testing.T) {
	requireSymlinks(t)
	base := caseInsensitiveDir(t)
	contextDir := filepath.Join(base, "Proj")
	writeTestFile(t, filepath.Join(contextDir, ".dockerignore"), ".env\nsecrets/\n")
	writeTestFile(t, filepath.Join(contextDir, ".env"), excludedMarker+" env")
	writeTestFile(t, filepath.Join(contextDir, "secrets", "token.txt"), excludedMarker+" token")
	writeTestFile(t, filepath.Join(contextDir, "app.py"), "kept app")
	symlinkTo(t, "../PROJ/secrets", filepath.Join(contextDir, "rel_upper"))
	symlinkTo(t, filepath.Join(base, "PROJ"), filepath.Join(contextDir, "abs_alias"))

	// The links resolve inside the context, so strict context checks accept them.
	for _, strict := range []bool{false, true} {
		for _, written := range []string{"Proj", "proj"} {
			for _, source := range []string{"rel_upper/token.txt", "abs_alias/.env", "abs_alias/secrets"} {
				built := buildLinkedSource(t, filepath.Join(base, written), source, strict)
				assert.Empty(t, built.names, "context %s, source %s, strict %v", written, source, strict)
			}
			built := buildLinkedSource(t, filepath.Join(base, written), "abs_alias/app.py", strict)
			assert.True(t, built.holds("kept app"), "context %s, strict %v", written, strict)
		}
	}
}
