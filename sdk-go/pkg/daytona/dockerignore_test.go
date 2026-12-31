// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dockerignoreCase struct {
	rules    string
	path     string
	excluded bool
}

// Expectations follow what `docker build` sends for the same rules, and are the cases the
// Python and TypeScript SDKs check.
var dockerignoreMatchCases = []dockerignoreCase{
	// Patterns are anchored at the context root, unlike .gitignore.
	{"*.pyc", "a.pyc", true},
	{"*.pyc", "src/a.pyc", false},
	{"node_modules", "node_modules/m/index.js", true},
	{"node_modules", "src/node_modules/index.js", false},
	{"README.md", "docs/README.md", false},
	// "**" spans directories, including none.
	{"**/*.pyc", "a.pyc", true},
	{"**/*.pyc", "src/deep/a.pyc", true},
	{"**/node_modules", "src/node_modules/index.js", true},
	{"data/**", "data/sub/3.csv", true},
	{"x/**/z.txt", "x/z.txt", true},
	{"x/**/z.txt", "x/y/w/z.txt", true},
	// "*" and "?" stay within one path segment.
	{"*", "dir/file", true},
	{"dir/*", "dir/sub/file", true},
	{"foo?bar", "fooXbar", true},
	{"foo?bar", "foo/bar", false},
	{"[ab].py", "a.py", true},
	{"[ab].py", "c.py", false},
	{"weird\\[1\\].txt", "weird[1].txt", true},
	// Leading and trailing slashes and dot segments are cleaned away.
	{"/README.md", "README.md", true},
	{".venv/", ".venv/bin/python", true},
	{"x/../logs", "logs/a.log", true},
	// Later rules override earlier ones.
	{".venv\n!.venv/keep.txt", ".venv/keep.txt", false},
	{".venv\n!.venv/keep.txt", ".venv/bin/python", true},
	{"*.py\n!*.py", "a.py", false},
	{"*.py\n!*.py\n*.py", "a.py", true},
	// A rule skipped for a parent directory is not checked against that parent again, so
	// repeating an exclusion after an exception does not re-exclude what is inside it.
	{"d\n!d/keep\nd", "d/keep", false},
	{"d\n!d/keep\nd", "d/other", true},
	{"d\n!d/keep\n**/d", "d/keep", false},
	{"node_modules\n!node_modules/local\n**/node_modules", "node_modules/local/index.js", false},
	{"node_modules\n!node_modules/local\n**/node_modules", "src/node_modules/index.js", true},
	{"d\n!d/sub\nd/sub/keep", "d/sub/keep", true},
	{"d\n!d/sub\nd/sub/keep", "d/sub/other", false},
	// Bracket expressions follow Go's regexp, POSIX classes included.
	{"[[:alpha:]]*", "app.py", true},
	{"[[:alpha:]]*", "9.txt", false},
	{"[[:digit:][:upper:]]*", "Upper.txt", true},
	{"[^a-m]*", "zeta", true},
	{"[^a-m]*", "alpha", false},
	{"[!a]*", "!x", true},
	{"\\d*", "9.txt", true},
	// Go regexp escapes, alternation and repetition reach Docker's regexp as they are.
	{"\\x41*", "A1", true},
	{"\\x{55}*", "Upper.txt", true},
	{"\\101*", "A1", true},
	{"tab\\tx", "tab\tx", true},
	{"[\\x41-\\x5a]*", "Upper.txt", true},
	{"\\Qa\\E.py", "a.py", true},
	{"a|U*", "app.py", true},
	{"a|U*", "Upper.txt", true},
	{"a|U*", "b.py", false},
	{"*.p{1}y", "a.py", true},
	{"x{,2}*", "x{,2}z", true},
	{"*.{py,txt}", "a.{py,txt}", true},
	{"*.{py,txt}", "a.py", false},
	{"Up$*", "Up$1", true},
	{"Up$*", "Up", false},
	// Comments, blank lines and "." match nothing.
	{"# a.py\n\n.", "a.py", false},
	{"\ufeffa.py\r\n", "a.py", true},
}

// Negated POSIX classes and \s/\S, alone, mixed and inside a negated class, as
// moby/patternmatcher v0.6.1 matches them. Names have the pattern's length, so every row reaches
// the class.
var dockerignoreNegatedClassCases = []dockerignoreCase{
	{"[[:^alpha:]]*", "app.py", false},
	{"[[:^alpha:]]*", "9.txt", true},
	{"[[:^alpha:]]*", "_x", true},
	{"[[:^alpha:]]*", " x", true},
	{"[[:^alpha:]]*", "\u000bx", true},
	{"[[:^alpha:]]*", "\u00a0x", true},
	{"[^[:^alpha:]]*", "app.py", true},
	{"[^[:^alpha:]]*", "9.txt", false},
	{"[^[:^alpha:]]*", "_x", false},
	{"[^[:^alpha:]]*", " x", false},
	{"[^[:^alpha:]]*", "\u000bx", false},
	{"[^[:^alpha:]]*", "\u00a0x", false},
	{"[a[:^alpha:]]x", "ax", true},
	{"[a[:^alpha:]]x", "bx", false},
	{"[a[:^alpha:]]x", "Ax", false},
	{"[a[:^alpha:]]x", "1x", true},
	{"[a[:^alpha:]]x", "_x", true},
	{"[a[:^alpha:]]x", ".x", true},
	{"[a[:^alpha:]]x", " x", true},
	{"[a[:^alpha:]]x", "\tx", true},
	{"[a[:^alpha:]]x", "\u000bx", true},
	{"[a[:^alpha:]]x", "\u00a0x", true},
	{"[^a[:^alpha:]]x", "ax", false},
	{"[^a[:^alpha:]]x", "bx", true},
	{"[^a[:^alpha:]]x", "Ax", true},
	{"[^a[:^alpha:]]x", "1x", false},
	{"[^a[:^alpha:]]x", "_x", false},
	{"[^a[:^alpha:]]x", ".x", false},
	{"[^a[:^alpha:]]x", " x", false},
	{"[^a[:^alpha:]]x", "\tx", false},
	{"[^a[:^alpha:]]x", "\u000bx", false},
	{"[^a[:^alpha:]]x", "\u00a0x", false},
	{"[[:^digit:][:^alpha:]]x", "ax", true},
	{"[[:^digit:][:^alpha:]]x", "bx", true},
	{"[[:^digit:][:^alpha:]]x", "Ax", true},
	{"[[:^digit:][:^alpha:]]x", "1x", true},
	{"[[:^digit:][:^alpha:]]x", "_x", true},
	{"[[:^digit:][:^alpha:]]x", ".x", true},
	{"[[:^digit:][:^alpha:]]x", " x", true},
	{"[[:^digit:][:^alpha:]]x", "\tx", true},
	{"[[:^digit:][:^alpha:]]x", "\u000bx", true},
	{"[[:^digit:][:^alpha:]]x", "\u00a0x", true},
	{"[^[:^digit:][:^alpha:]]x", "ax", false},
	{"[^[:^digit:][:^alpha:]]x", "bx", false},
	{"[^[:^digit:][:^alpha:]]x", "Ax", false},
	{"[^[:^digit:][:^alpha:]]x", "1x", false},
	{"[^[:^digit:][:^alpha:]]x", "_x", false},
	{"[^[:^digit:][:^alpha:]]x", ".x", false},
	{"[^[:^digit:][:^alpha:]]x", " x", false},
	{"[^[:^digit:][:^alpha:]]x", "\tx", false},
	{"[^[:^digit:][:^alpha:]]x", "\u000bx", false},
	{"[^[:^digit:][:^alpha:]]x", "\u00a0x", false},
	{"[[:^space:]]x", "ax", true},
	{"[[:^space:]]x", "bx", true},
	{"[[:^space:]]x", "Ax", true},
	{"[[:^space:]]x", "1x", true},
	{"[[:^space:]]x", "_x", true},
	{"[[:^space:]]x", ".x", true},
	{"[[:^space:]]x", " x", false},
	{"[[:^space:]]x", "\tx", false},
	{"[[:^space:]]x", "\u000bx", false},
	{"[[:^space:]]x", "\u00a0x", true},
	{"[[:^alpha:]\\S]x", "ax", true},
	{"[[:^alpha:]\\S]x", "bx", true},
	{"[[:^alpha:]\\S]x", "Ax", true},
	{"[[:^alpha:]\\S]x", "1x", true},
	{"[[:^alpha:]\\S]x", "_x", true},
	{"[[:^alpha:]\\S]x", ".x", true},
	{"[[:^alpha:]\\S]x", " x", true},
	{"[[:^alpha:]\\S]x", "\tx", true},
	{"[[:^alpha:]\\S]x", "\u000bx", true},
	{"[[:^alpha:]\\S]x", "\u00a0x", true},
	{"[^[:^space:]\\S]x", "ax", false},
	{"[^[:^space:]\\S]x", "bx", false},
	{"[^[:^space:]\\S]x", "Ax", false},
	{"[^[:^space:]\\S]x", "1x", false},
	{"[^[:^space:]\\S]x", "_x", false},
	{"[^[:^space:]\\S]x", ".x", false},
	{"[^[:^space:]\\S]x", " x", true},
	{"[^[:^space:]\\S]x", "\tx", true},
	{"[^[:^space:]\\S]x", "\u000bx", false},
	{"[^[:^space:]\\S]x", "\u00a0x", false},
	{"[[:^space:]\\S]x", "ax", true},
	{"[[:^space:]\\S]x", "bx", true},
	{"[[:^space:]\\S]x", "Ax", true},
	{"[[:^space:]\\S]x", "1x", true},
	{"[[:^space:]\\S]x", "_x", true},
	{"[[:^space:]\\S]x", ".x", true},
	{"[[:^space:]\\S]x", " x", false},
	{"[[:^space:]\\S]x", "\tx", false},
	{"[[:^space:]\\S]x", "\u000bx", true},
	{"[[:^space:]\\S]x", "\u00a0x", true},
	{"[^[:^space:]\\s]x", "ax", false},
	{"[^[:^space:]\\s]x", "bx", false},
	{"[^[:^space:]\\s]x", "Ax", false},
	{"[^[:^space:]\\s]x", "1x", false},
	{"[^[:^space:]\\s]x", "_x", false},
	{"[^[:^space:]\\s]x", ".x", false},
	{"[^[:^space:]\\s]x", " x", false},
	{"[^[:^space:]\\s]x", "\tx", false},
	{"[^[:^space:]\\s]x", "\u000bx", true},
	{"[^[:^space:]\\s]x", "\u00a0x", false},
	{"[\\s[:^alpha:]]x", "ax", false},
	{"[\\s[:^alpha:]]x", "bx", false},
	{"[\\s[:^alpha:]]x", "Ax", false},
	{"[\\s[:^alpha:]]x", "1x", true},
	{"[\\s[:^alpha:]]x", "_x", true},
	{"[\\s[:^alpha:]]x", ".x", true},
	{"[\\s[:^alpha:]]x", " x", true},
	{"[\\s[:^alpha:]]x", "\tx", true},
	{"[\\s[:^alpha:]]x", "\u000bx", true},
	{"[\\s[:^alpha:]]x", "\u00a0x", true},
	{"[^\\s[:^alpha:]]x", "ax", true},
	{"[^\\s[:^alpha:]]x", "bx", true},
	{"[^\\s[:^alpha:]]x", "Ax", true},
	{"[^\\s[:^alpha:]]x", "1x", false},
	{"[^\\s[:^alpha:]]x", "_x", false},
	{"[^\\s[:^alpha:]]x", ".x", false},
	{"[^\\s[:^alpha:]]x", " x", false},
	{"[^\\s[:^alpha:]]x", "\tx", false},
	{"[^\\s[:^alpha:]]x", "\u000bx", false},
	{"[^\\s[:^alpha:]]x", "\u00a0x", false},
	{"[a\\S]x", "ax", true},
	{"[a\\S]x", "bx", true},
	{"[a\\S]x", "Ax", true},
	{"[a\\S]x", "1x", true},
	{"[a\\S]x", "_x", true},
	{"[a\\S]x", ".x", true},
	{"[a\\S]x", " x", false},
	{"[a\\S]x", "\tx", false},
	{"[a\\S]x", "\u000bx", true},
	{"[a\\S]x", "\u00a0x", true},
	{"[^a\\S]x", "ax", false},
	{"[^a\\S]x", "bx", false},
	{"[^a\\S]x", "Ax", false},
	{"[^a\\S]x", "1x", false},
	{"[^a\\S]x", "_x", false},
	{"[^a\\S]x", ".x", false},
	{"[^a\\S]x", " x", true},
	{"[^a\\S]x", "\tx", true},
	{"[^a\\S]x", "\u000bx", false},
	{"[^a\\S]x", "\u00a0x", false},
	{"[^a\\s]x", "ax", false},
	{"[^a\\s]x", "bx", true},
	{"[^a\\s]x", "Ax", true},
	{"[^a\\s]x", "1x", true},
	{"[^a\\s]x", "_x", true},
	{"[^a\\s]x", ".x", true},
	{"[^a\\s]x", " x", false},
	{"[^a\\s]x", "\tx", false},
	{"[^a\\s]x", "\u000bx", true},
	{"[^a\\s]x", "\u00a0x", true},
	{"[\\s]x", "ax", false},
	{"[\\s]x", "bx", false},
	{"[\\s]x", "Ax", false},
	{"[\\s]x", "1x", false},
	{"[\\s]x", "_x", false},
	{"[\\s]x", ".x", false},
	{"[\\s]x", " x", true},
	{"[\\s]x", "\tx", true},
	{"[\\s]x", "\u000bx", false},
	{"[\\s]x", "\u00a0x", false},
	{"\\sx", "ax", false},
	{"\\sx", "bx", false},
	{"\\sx", "Ax", false},
	{"\\sx", "1x", false},
	{"\\sx", "_x", false},
	{"\\sx", ".x", false},
	{"\\sx", " x", true},
	{"\\sx", "\tx", true},
	{"\\sx", "\u000bx", false},
	{"\\sx", "\u00a0x", false},
	{"\\Sx", "ax", true},
	{"\\Sx", "bx", true},
	{"\\Sx", "Ax", true},
	{"\\Sx", "1x", true},
	{"\\Sx", "_x", true},
	{"\\Sx", ".x", true},
	{"\\Sx", " x", false},
	{"\\Sx", "\tx", false},
	{"\\Sx", "\u000bx", true},
	{"\\Sx", "\u00a0x", true},
}

// Cases where Go's regexp and glob syntax differ from the other SDKs' regexp engines, as
// moby/patternmatcher v0.6.1 decides them.
var dockerignoreSyntaxCases = []dockerignoreCase{
	{"a{01}*", "a{01}x", true},
	{"a{1,02}*", "a{1,02}x", true},
	{"*^{2}x", "x", true},
	{"*\\b{2}x", "x", true},
	{"a\\x{D800}*", "a", false},
	{"[\\x{D800}a]", "a", true},
	{"[^\\x{D800}]", "a", true},
	{"a*\\", "ab", false},
	{"x\n/!keep", "keep", false},
	{"*\n/!keep", "keep", false},
	{"*\n/!keep", "other", true},
	{"/ a", "a", true},
	{"a{1001}", "a{1001}", true},
}

// Docker fails the build on each of these, so uploading the rest would fail open.
var dockerignoreInvalidPatterns = []string{
	"[",
	"!",
	"abc\\",
	"[]a]",
	"[-a]",
	"[a-]",
	"[z-a]",
	"[[:foo:]]",
	"[[:^foo:]]",
	"[[:constructor:]]",
	"a{1001}*",
	"b{2,1}*",
	"*{2}",
	"\\1a",
	"!/",
	"//!",
	"!/..",
	"*\\",
	"a{1001}*",
	"\\x{}*",
	"[[:^constructor:]]",
	"[[:toString:]]",
}

func loadTestDockerignore(t *testing.T, dir, rules string) *dockerIgnore {
	t.Helper()
	dockerignorePath := filepath.Join(dir, ".dockerignore")
	require.NoError(t, os.WriteFile(dockerignorePath, []byte(rules), 0o644))
	ignore, err := loadDockerignore(dockerignorePath)
	require.NoError(t, err)
	require.NotNil(t, ignore)
	return ignore
}

func archivePaths(t *testing.T, ignore *dockerIgnore, source string) []string {
	t.Helper()
	entries, err := ignore.contextEntries(source, "ctx")
	require.NoError(t, err)
	paths := []string{}
	for _, entry := range entries {
		paths = append(paths, filepath.ToSlash(entry.archivePath))
	}
	return paths
}

func TestDockerignoreMatchesLikeDocker(t *testing.T) {
	for _, cases := range [][]dockerignoreCase{dockerignoreMatchCases, dockerignoreNegatedClassCases, dockerignoreSyntaxCases} {
		for _, tc := range cases {
			ignore := loadTestDockerignore(t, t.TempDir(), tc.rules)
			assert.Equal(t, tc.excluded, ignore.excludes(tc.path), "rules %q, path %q", tc.rules, tc.path)
		}
	}
}

func TestDockerignoreUnicodeClassMatchesLikeDocker(t *testing.T) {
	// Docker's patterns are Go regexps, so Unicode classes work as they do there.
	ignore := loadTestDockerignore(t, t.TempDir(), "\\p{Lu}*\n")
	assert.True(t, ignore.excludes("Upper.txt"))
	assert.False(t, ignore.excludes("lower.txt"))
}

func TestDockerignoreInvalidPatternFails(t *testing.T) {
	for _, rule := range dockerignoreInvalidPatterns {
		dir := t.TempDir()
		dockerignorePath := filepath.Join(dir, ".dockerignore")
		require.NoError(t, os.WriteFile(dockerignorePath, []byte("*.log\n"+rule+"\n"), 0o644))

		ignore, err := loadDockerignore(dockerignorePath)

		require.Error(t, err, "rule %q", rule)
		assert.Nil(t, ignore)
		assert.Contains(t, err.Error(), ".dockerignore:2: invalid pattern", "rule %q", rule)
	}
}

func TestDockerignoreBackslashIsAnEscapeOutsideWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a backslash is a path separator on Windows")
	}
	ignore := loadTestDockerignore(t, t.TempDir(), "build\\.out\n")
	assert.True(t, ignore.excludes("build.out"))
	assert.False(t, ignore.excludes("build/out"))

	// Docker hands "\o" to the regexp, which rejects it.
	dockerignorePath := filepath.Join(t.TempDir(), ".dockerignore")
	require.NoError(t, os.WriteFile(dockerignorePath, []byte("build\\out\n"), 0o644))
	_, err := loadDockerignore(dockerignorePath)
	require.Error(t, err)
}

func TestDockerignoreReadsAnExclusionExposedByCleaningLikeDocker(t *testing.T) {
	// Docker cleans each pattern twice, the second time with its "!", so "/!keep" re-includes keep.
	ignore := loadTestDockerignore(t, t.TempDir(), "*\n/!keep\n/ /\n")
	assert.False(t, ignore.excludes("keep"))
	assert.True(t, ignore.excludes("other"))
	require.Len(t, ignore.patterns, 2)
}

func TestDockerignoreNeverExcludesContextRoot(t *testing.T) {
	assert.False(t, loadTestDockerignore(t, t.TempDir(), "**").excludes("."))
}

func TestDockerignoreMissingOrEmptyLoadsAsNil(t *testing.T) {
	dir := t.TempDir()
	dockerignorePath := filepath.Join(dir, ".dockerignore")

	for _, candidate := range []string{"", dockerignorePath, dir} {
		ignore, err := loadDockerignore(candidate)
		require.NoError(t, err)
		assert.Nil(t, ignore)
	}

	require.NoError(t, os.WriteFile(dockerignorePath, []byte("# nothing\n\n"), 0o644))
	ignore, err := loadDockerignore(dockerignorePath)
	require.NoError(t, err)
	assert.Nil(t, ignore)
}

func TestDockerignoreDoesNotFilterPathsOutsideTheContext(t *testing.T) {
	dir := t.TempDir()
	contextDir := filepath.Join(dir, "ctx")
	require.NoError(t, os.Mkdir(contextDir, 0o755))
	outside := filepath.Join(dir, "elsewhere.txt")
	require.NoError(t, os.WriteFile(outside, []byte("outside"), 0o644))
	ignore := loadTestDockerignore(t, contextDir, "*\n")

	_, inside := ignore.relative(outside)
	assert.False(t, inside)
	assert.Equal(t, []string{"ctx"}, archivePaths(t, ignore, outside))
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func TestContextEntriesKeepArchiveOrderAndSkipExcludedEntries(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "src", "deep", "b.py"), "b")
	writeTestFile(t, filepath.Join(dir, "src", "a.pyc"), "a")
	writeTestFile(t, filepath.Join(dir, "a.pyc"), "a")
	writeTestFile(t, filepath.Join(dir, "app.py"), "app")
	ignore := loadTestDockerignore(t, dir, "*.pyc\n")

	assert.Equal(t, []string{
		"ctx", "ctx/.dockerignore", "ctx/app.py", "ctx/src", "ctx/src/a.pyc", "ctx/src/deep", "ctx/src/deep/b.py",
	}, archivePaths(t, ignore, dir))
}

func TestContextEntriesReincludedFileBringsItsExcludedParents(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".venv", "lib", "keep.txt"), "keep")
	writeTestFile(t, filepath.Join(dir, ".venv", "python3"), "host interpreter")
	ignore := loadTestDockerignore(t, dir, ".venv\n!.venv/lib/keep.txt\n")

	assert.Equal(t, []string{
		"ctx", "ctx/.dockerignore", "ctx/.venv", "ctx/.venv/lib", "ctx/.venv/lib/keep.txt",
	}, archivePaths(t, ignore, dir))
}

func TestContextEntriesLeaveOutAnExcludedSourceEntirely(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".venv", "bin", "python3"), "host interpreter")
	ignore := loadTestDockerignore(t, dir, ".venv\n")

	assert.Empty(t, archivePaths(t, ignore, filepath.Join(dir, ".venv")))
	assert.Empty(t, archivePaths(t, ignore, filepath.Join(dir, ".venv", "bin", "python3")))
}

func TestContextEntriesNestedSourceUsesTheRulesOfItsParents(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "d", "keep"), "keep")
	writeTestFile(t, filepath.Join(dir, "d", "other"), "other")
	writeTestFile(t, filepath.Join(dir, "d", "sub", "keep"), "keep")
	reapplied := loadTestDockerignore(t, dir, "d\n!d/keep\nd\n")

	assert.Equal(t, []string{"ctx", "ctx/keep"}, archivePaths(t, reapplied, filepath.Join(dir, "d")))
	assert.Equal(t, []string{"ctx"}, archivePaths(t, reapplied, filepath.Join(dir, "d", "keep")))
	assert.Empty(t, archivePaths(t, loadTestDockerignore(t, dir, "d\n"), filepath.Join(dir, "d", "sub", "keep")))
}

func TestContextEntriesDoNotWalkAnExcludedDirectoryWithoutExceptions(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "node_modules", "pkg", "index.js"), "js")
	// An unreadable directory fails the walk if it is ever listed.
	require.NoError(t, os.Chmod(filepath.Join(dir, "node_modules"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "node_modules"), 0o755) })
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("directory permissions are not enforced")
	}
	ignore := loadTestDockerignore(t, dir, "node_modules\n!keep.txt\n")

	assert.Equal(t, []string{"ctx", "ctx/.dockerignore"}, archivePaths(t, ignore, dir))
}

func TestContextEntriesKeepSymlinksAsLinks(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	writeTestFile(t, filepath.Join(outside, "secret.txt"), "secret")
	contextDir := filepath.Join(dir, "ctx")
	require.NoError(t, os.Mkdir(contextDir, 0o755))
	if err := os.Symlink(outside, filepath.Join(contextDir, "link")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	ignore := loadTestDockerignore(t, contextDir, "*.log\n")

	assert.Equal(t, []string{"ctx", "ctx/.dockerignore", "ctx/link"}, archivePaths(t, ignore, contextDir))
	assert.Equal(t, []string{"ctx"}, archivePaths(t, ignore, filepath.Join(contextDir, "link")))
	assert.False(t, strings.Contains(strings.Join(archivePaths(t, ignore, contextDir), ","), "secret"))
}
