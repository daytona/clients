// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package dockerignore

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type matchCase struct {
	rules    string
	path     string
	excluded bool
}

// Expectations follow what `docker build` sends for the same rules.
var matchCases = []matchCase{
	// Patterns are anchored at the context root, unlike .gitignore.
	{"*.pyc", "a.pyc", true},
	{"*.pyc", "src/a.pyc", false},
	{"node_modules", "node_modules/m/index.js", true},
	{"node_modules", "src/node_modules/index.js", false},
	{"README.md", "docs/README.md", false},
	// "**" spans directories, including none.
	{"**/*.pem", "server.pem", true},
	{"**/*.pem", "keys/server.pem", true},
	{"**/*.pem", "a/b/c/server.pem", true},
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
	// Leading and trailing slashes and dot segments are cleaned away.
	{"/.env", ".env", true},
	{"/.env", "src/.env", false},
	{"/secrets/", "secrets/a.txt", true},
	{"/secrets/", "secrets/deep/b.txt", true},
	{"/secrets/", "src/secrets/a.txt", false},
	{".venv/", ".venv/bin/python", true},
	{"x/../logs", "logs/a.log", true},
	// Later rules override earlier ones.
	{".venv\n!.venv/keep.txt", ".venv/keep.txt", false},
	{".venv\n!.venv/keep.txt", ".venv/bin/python", true},
	{"*.py\n!*.py", "a.py", false},
	{"*.py\n!*.py\n*.py", "a.py", true},
	// A rule skipped for a parent directory is not checked against that parent again.
	{"d\n!d/keep\nd", "d/keep", false},
	{"d\n!d/keep\nd", "d/other", true},
	{"d\n!d/sub\nd/sub/keep", "d/sub/keep", true},
	{"d\n!d/sub\nd/sub/keep", "d/sub/other", false},
	// Comments, blank lines and "." match nothing.
	{"# a.py\n\n.", "a.py", false},
	{"\ufeffa.py\r\n", "a.py", true},
}

// Docker fails the build on each of these, so uploading the rest would fail open.
var invalidPatterns = []string{"[", "!", "[z-a]", "[[:foo:]]", "!/", "a{1001}*"}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func loadRules(t *testing.T, dir, rules string) *Rules {
	t.Helper()
	writeFile(t, filepath.Join(dir, FileName), rules)
	loaded, err := Load(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatalf("Load returned an error: %v", err)
	}
	return loaded
}

func TestRulesMatchLikeDocker(t *testing.T) {
	for _, tc := range matchCases {
		rules := loadRules(t, t.TempDir(), tc.rules)
		if got := rules.Excludes(tc.path); got != tc.excluded {
			t.Errorf("rules %q, path %q: excluded %v, want %v", tc.rules, tc.path, got, tc.excluded)
		}
	}
}

func TestInvalidPatternFailsTheLoad(t *testing.T) {
	for _, rule := range invalidPatterns {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, FileName), "*.log\n"+rule+"\n")
		_, err := Load(filepath.Join(dir, "Dockerfile"))
		if err == nil || !strings.Contains(err.Error(), ".dockerignore:2: invalid pattern") {
			t.Errorf("rule %q: expected an invalid pattern error, got %v", rule, err)
		}
	}
}

func TestContextRootIsNeverExcluded(t *testing.T) {
	if loadRules(t, t.TempDir(), "**\n").Excludes(".") {
		t.Error("the context root was excluded")
	}
}

func TestMissingIgnoreFileExcludesNothing(t *testing.T) {
	rules, err := Load(filepath.Join(t.TempDir(), "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !rules.Empty() || rules.Excludes(".env") {
		t.Error("rules without an ignore file exclude something")
	}
	var none *Rules
	if none.Excludes(".env") || none.MayIncludeBelow("x") {
		t.Error("nil rules exclude something")
	}
}

func TestDockerfileSpecificIgnoreFileTakesPrecedence(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, FileName), "app.py\n")

	rules, err := Load(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !rules.Excludes("app.py") || rules.Excludes(".env") {
		t.Fatal("the context .dockerignore was not applied")
	}

	writeFile(t, filepath.Join(dir, "Dockerfile.dockerignore"), ".env\n")
	rules, err = Load(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !rules.Excludes(".env") {
		t.Error("Dockerfile.dockerignore was not applied")
	}
	if rules.Excludes("app.py") {
		t.Error("the context .dockerignore was applied next to Dockerfile.dockerignore")
	}

	// The ignore file is named after the Dockerfile it belongs to.
	rules, err = Load(filepath.Join(dir, "Other.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !rules.Excludes("app.py") || rules.Excludes(".env") {
		t.Error("another Dockerfile's ignore file was applied")
	}

	// An empty Dockerfile-specific file still replaces the context .dockerignore.
	writeFile(t, filepath.Join(dir, "Dockerfile.dockerignore"), "# nothing\n")
	rules, err = Load(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !rules.Empty() {
		t.Error("an empty Dockerfile.dockerignore did not replace .dockerignore")
	}
}

func TestRelativeResolvesLinkedParentDirectories(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, ".env"), "env")
	writeFile(t, filepath.Join(root, "secrets", "token.txt"), "token")
	writeFile(t, filepath.Join(root, "outside", "x"), "x")
	contextDir := filepath.Join(root, "ctx")
	writeFile(t, filepath.Join(contextDir, ".env"), "env")
	writeFile(t, filepath.Join(contextDir, "secrets", "token.txt"), "token")
	symlink(t, ".", filepath.Join(contextDir, "alias_root"))
	symlink(t, "secrets", filepath.Join(contextDir, "alias_sec"))
	symlink(t, filepath.Join(root, "outside"), filepath.Join(contextDir, "alias_out"))
	rules := loadRules(t, contextDir, ".env\n**/secrets\n")

	cases := map[string]string{
		".":                    ".",
		".env":                 ".env",
		"alias_root/.env":      ".env",
		"alias_sec/token.txt":  "secrets/token.txt",
		"alias_root/alias_sec": "alias_sec",
		// A link that is itself the path is matched by its own name.
		"alias_root": "alias_root",
		"alias_sec":  "alias_sec",
	}
	for path, want := range cases {
		got, inside := rules.Relative(filepath.Join(contextDir, path))
		if !inside || got != want {
			t.Errorf("Relative(%q) = %q, %v; want %q", path, got, inside, want)
		}
	}
	if _, inside := rules.Relative(filepath.Join(contextDir, "alias_out", "x")); inside {
		t.Error("a path through a link that leaves the context was taken as inside")
	}
	for _, path := range []string{"alias_root/.env", "alias_sec/token.txt"} {
		source, _ := rules.Source(filepath.Join(contextDir, path))
		if !source.Excludes(".") {
			t.Errorf("%s reaches an excluded file but was not excluded", path)
		}
	}
}

func TestRelativeKeepsAContextReachedThroughALink(t *testing.T) {
	root := t.TempDir()
	realContext := filepath.Join(root, "real")
	writeFile(t, filepath.Join(realContext, ".env"), "env")
	linkedContext := filepath.Join(root, "linked")
	symlink(t, realContext, linkedContext)
	rules := loadRules(t, linkedContext, ".env\n")

	for path, want := range map[string]string{linkedContext: ".", filepath.Join(linkedContext, ".env"): ".env"} {
		got, inside := rules.Relative(path)
		if !inside || got != want {
			t.Errorf("Relative(%q) = %q, %v; want %q", path, got, inside, want)
		}
	}
}

func TestSourceIsMatchedByEveryNameItHas(t *testing.T) {
	for _, rules := range []string{"packages/app/.env\n", "packages/*/.env\n", "node_modules\n", "**/.env\n"} {
		contextDir := t.TempDir()
		writeFile(t, filepath.Join(contextDir, "packages", "app", ".env"), "env")
		writeFile(t, filepath.Join(contextDir, "packages", "app", "index.js"), "js")
		if err := os.Mkdir(filepath.Join(contextDir, "node_modules"), 0o755); err != nil {
			t.Fatal(err)
		}
		symlink(t, "../packages/app", filepath.Join(contextDir, "node_modules", "app"))
		loaded := loadRules(t, contextDir, rules)

		source, inside := loaded.Source(filepath.Join(contextDir, "node_modules", "app", ".env"))
		if !inside || !source.Excludes(".") {
			t.Errorf("rules %q: node_modules/app/.env was not excluded", rules)
		}
		source, _ = loaded.Source(filepath.Join(contextDir, "packages", "app", "index.js"))
		if source.Excludes(".") {
			t.Errorf("rules %q: packages/app/index.js was excluded", rules)
		}
	}
}
