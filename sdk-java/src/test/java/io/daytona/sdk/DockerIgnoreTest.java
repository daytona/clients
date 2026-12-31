// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaException;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.Arguments;
import org.junit.jupiter.params.provider.MethodSource;
import org.junit.jupiter.params.provider.ValueSource;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.stream.Stream;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.junit.jupiter.api.Assumptions.assumeTrue;

class DockerIgnoreTest {
    @TempDir
    Path dir;

    private static Arguments row(String rules, String path, boolean excluded) {
        return Arguments.of(rules, path, excluded);
    }

    // Expectations follow what `docker build` sends for the same rules, and are the cases the Python
    // and TypeScript SDKs check.
    static Stream<Arguments> dockerCases() {
        return Stream.of(
                // Patterns are anchored at the context root, unlike .gitignore.
                row("*.pyc", "a.pyc", true),
                row("*.pyc", "src/a.pyc", false),
                row("node_modules", "node_modules/m/index.js", true),
                row("node_modules", "src/node_modules/index.js", false),
                row("README.md", "docs/README.md", false),
                // "**" spans directories, including none.
                row("**/*.pyc", "a.pyc", true),
                row("**/*.pyc", "src/deep/a.pyc", true),
                row("**/node_modules", "src/node_modules/index.js", true),
                row("data/**", "data/sub/3.csv", true),
                row("x/**/z.txt", "x/z.txt", true),
                row("x/**/z.txt", "x/y/w/z.txt", true),
                // "*" and "?" stay within one path segment.
                row("*", "dir/file", true),
                row("dir/*", "dir/sub/file", true),
                row("foo?bar", "fooXbar", true),
                row("foo?bar", "foo/bar", false),
                row("[ab].py", "a.py", true),
                row("[ab].py", "c.py", false),
                row("weird\\[1\\].txt", "weird[1].txt", true),
                // Leading and trailing slashes and dot segments are cleaned away.
                row("/README.md", "README.md", true),
                row(".venv/", ".venv/bin/python", true),
                row("x/../logs", "logs/a.log", true),
                // Later rules override earlier ones.
                row(".venv\n!.venv/keep.txt", ".venv/keep.txt", false),
                row(".venv\n!.venv/keep.txt", ".venv/bin/python", true),
                row("*.py\n!*.py", "a.py", false),
                row("*.py\n!*.py\n*.py", "a.py", true),
                // A rule skipped for a parent directory is not checked against that parent again, so
                // repeating an exclusion after an exception does not re-exclude what is inside it.
                row("d\n!d/keep\nd", "d/keep", false),
                row("d\n!d/keep\nd", "d/other", true),
                row("d\n!d/keep\n**/d", "d/keep", false),
                row("node_modules\n!node_modules/local\n**/node_modules", "node_modules/local/index.js", false),
                row("node_modules\n!node_modules/local\n**/node_modules", "src/node_modules/index.js", true),
                row("d\n!d/sub\nd/sub/keep", "d/sub/keep", true),
                row("d\n!d/sub\nd/sub/keep", "d/sub/other", false),
                // Bracket expressions follow Go's regexp, POSIX classes included.
                row("[[:alpha:]]*", "app.py", true),
                row("[[:alpha:]]*", "9.txt", false),
                row("[[:digit:][:upper:]]*", "Upper.txt", true),
                row("[^a-m]*", "zeta", true),
                row("[^a-m]*", "alpha", false),
                row("[!a]*", "!x", true),
                row("\\d*", "9.txt", true),
                // Go regexp escapes, alternation and repetition reach Docker's regexp as they are.
                row("\\x41*", "A1", true),
                row("\\x{55}*", "Upper.txt", true),
                row("\\101*", "A1", true),
                row("tab\\tx", "tab\tx", true),
                row("[\\x41-\\x5a]*", "Upper.txt", true),
                row("\\Qa\\E.py", "a.py", true),
                row("a|U*", "app.py", true),
                row("a|U*", "Upper.txt", true),
                row("a|U*", "b.py", false),
                row("*.p{1}y", "a.py", true),
                row("x{,2}*", "x{,2}z", true),
                row("*.{py,txt}", "a.{py,txt}", true),
                row("*.{py,txt}", "a.py", false),
                row("Up$*", "Up$1", true),
                row("Up$*", "Up", false),
                // Comments, blank lines and "." match nothing.
                row("# a.py\n\n.", "a.py", false),
                row("\ufeffa.py\r\n", "a.py", true)
        );
    }

    // Negated POSIX classes and \s/\S, alone, mixed and inside a negated class, as
    // moby/patternmatcher v0.6.1 matches them. Names have the pattern's length, so every row reaches
    // the class.
    static Stream<Arguments> negatedClassCases() {
        return Stream.of(
                row("[[:^alpha:]]*", "app.py", false),
                row("[[:^alpha:]]*", "9.txt", true),
                row("[[:^alpha:]]*", "_x", true),
                row("[[:^alpha:]]*", " x", true),
                row("[[:^alpha:]]*", "\013x", true),
                row("[[:^alpha:]]*", "\u00a0x", true),
                row("[^[:^alpha:]]*", "app.py", true),
                row("[^[:^alpha:]]*", "9.txt", false),
                row("[^[:^alpha:]]*", "_x", false),
                row("[^[:^alpha:]]*", " x", false),
                row("[^[:^alpha:]]*", "\013x", false),
                row("[^[:^alpha:]]*", "\u00a0x", false),
                row("[a[:^alpha:]]x", "ax", true),
                row("[a[:^alpha:]]x", "bx", false),
                row("[a[:^alpha:]]x", "Ax", false),
                row("[a[:^alpha:]]x", "1x", true),
                row("[a[:^alpha:]]x", "_x", true),
                row("[a[:^alpha:]]x", ".x", true),
                row("[a[:^alpha:]]x", " x", true),
                row("[a[:^alpha:]]x", "\tx", true),
                row("[a[:^alpha:]]x", "\013x", true),
                row("[a[:^alpha:]]x", "\u00a0x", true),
                row("[^a[:^alpha:]]x", "ax", false),
                row("[^a[:^alpha:]]x", "bx", true),
                row("[^a[:^alpha:]]x", "Ax", true),
                row("[^a[:^alpha:]]x", "1x", false),
                row("[^a[:^alpha:]]x", "_x", false),
                row("[^a[:^alpha:]]x", ".x", false),
                row("[^a[:^alpha:]]x", " x", false),
                row("[^a[:^alpha:]]x", "\tx", false),
                row("[^a[:^alpha:]]x", "\013x", false),
                row("[^a[:^alpha:]]x", "\u00a0x", false),
                row("[[:^digit:][:^alpha:]]x", "ax", true),
                row("[[:^digit:][:^alpha:]]x", "bx", true),
                row("[[:^digit:][:^alpha:]]x", "Ax", true),
                row("[[:^digit:][:^alpha:]]x", "1x", true),
                row("[[:^digit:][:^alpha:]]x", "_x", true),
                row("[[:^digit:][:^alpha:]]x", ".x", true),
                row("[[:^digit:][:^alpha:]]x", " x", true),
                row("[[:^digit:][:^alpha:]]x", "\tx", true),
                row("[[:^digit:][:^alpha:]]x", "\013x", true),
                row("[[:^digit:][:^alpha:]]x", "\u00a0x", true),
                row("[^[:^digit:][:^alpha:]]x", "ax", false),
                row("[^[:^digit:][:^alpha:]]x", "bx", false),
                row("[^[:^digit:][:^alpha:]]x", "Ax", false),
                row("[^[:^digit:][:^alpha:]]x", "1x", false),
                row("[^[:^digit:][:^alpha:]]x", "_x", false),
                row("[^[:^digit:][:^alpha:]]x", ".x", false),
                row("[^[:^digit:][:^alpha:]]x", " x", false),
                row("[^[:^digit:][:^alpha:]]x", "\tx", false),
                row("[^[:^digit:][:^alpha:]]x", "\013x", false),
                row("[^[:^digit:][:^alpha:]]x", "\u00a0x", false),
                row("[[:^space:]]x", "ax", true),
                row("[[:^space:]]x", "bx", true),
                row("[[:^space:]]x", "Ax", true),
                row("[[:^space:]]x", "1x", true),
                row("[[:^space:]]x", "_x", true),
                row("[[:^space:]]x", ".x", true),
                row("[[:^space:]]x", " x", false),
                row("[[:^space:]]x", "\tx", false),
                row("[[:^space:]]x", "\013x", false),
                row("[[:^space:]]x", "\u00a0x", true),
                row("[[:^alpha:]\\S]x", "ax", true),
                row("[[:^alpha:]\\S]x", "bx", true),
                row("[[:^alpha:]\\S]x", "Ax", true),
                row("[[:^alpha:]\\S]x", "1x", true),
                row("[[:^alpha:]\\S]x", "_x", true),
                row("[[:^alpha:]\\S]x", ".x", true),
                row("[[:^alpha:]\\S]x", " x", true),
                row("[[:^alpha:]\\S]x", "\tx", true),
                row("[[:^alpha:]\\S]x", "\013x", true),
                row("[[:^alpha:]\\S]x", "\u00a0x", true),
                row("[^[:^space:]\\S]x", "ax", false),
                row("[^[:^space:]\\S]x", "bx", false),
                row("[^[:^space:]\\S]x", "Ax", false),
                row("[^[:^space:]\\S]x", "1x", false),
                row("[^[:^space:]\\S]x", "_x", false),
                row("[^[:^space:]\\S]x", ".x", false),
                row("[^[:^space:]\\S]x", " x", true),
                row("[^[:^space:]\\S]x", "\tx", true),
                row("[^[:^space:]\\S]x", "\013x", false),
                row("[^[:^space:]\\S]x", "\u00a0x", false),
                row("[[:^space:]\\S]x", "ax", true),
                row("[[:^space:]\\S]x", "bx", true),
                row("[[:^space:]\\S]x", "Ax", true),
                row("[[:^space:]\\S]x", "1x", true),
                row("[[:^space:]\\S]x", "_x", true),
                row("[[:^space:]\\S]x", ".x", true),
                row("[[:^space:]\\S]x", " x", false),
                row("[[:^space:]\\S]x", "\tx", false),
                row("[[:^space:]\\S]x", "\013x", true),
                row("[[:^space:]\\S]x", "\u00a0x", true),
                row("[^[:^space:]\\s]x", "ax", false),
                row("[^[:^space:]\\s]x", "bx", false),
                row("[^[:^space:]\\s]x", "Ax", false),
                row("[^[:^space:]\\s]x", "1x", false),
                row("[^[:^space:]\\s]x", "_x", false),
                row("[^[:^space:]\\s]x", ".x", false),
                row("[^[:^space:]\\s]x", " x", false),
                row("[^[:^space:]\\s]x", "\tx", false),
                row("[^[:^space:]\\s]x", "\013x", true),
                row("[^[:^space:]\\s]x", "\u00a0x", false),
                row("[\\s[:^alpha:]]x", "ax", false),
                row("[\\s[:^alpha:]]x", "bx", false),
                row("[\\s[:^alpha:]]x", "Ax", false),
                row("[\\s[:^alpha:]]x", "1x", true),
                row("[\\s[:^alpha:]]x", "_x", true),
                row("[\\s[:^alpha:]]x", ".x", true),
                row("[\\s[:^alpha:]]x", " x", true),
                row("[\\s[:^alpha:]]x", "\tx", true),
                row("[\\s[:^alpha:]]x", "\013x", true),
                row("[\\s[:^alpha:]]x", "\u00a0x", true),
                row("[^\\s[:^alpha:]]x", "ax", true),
                row("[^\\s[:^alpha:]]x", "bx", true),
                row("[^\\s[:^alpha:]]x", "Ax", true),
                row("[^\\s[:^alpha:]]x", "1x", false),
                row("[^\\s[:^alpha:]]x", "_x", false),
                row("[^\\s[:^alpha:]]x", ".x", false),
                row("[^\\s[:^alpha:]]x", " x", false),
                row("[^\\s[:^alpha:]]x", "\tx", false),
                row("[^\\s[:^alpha:]]x", "\013x", false),
                row("[^\\s[:^alpha:]]x", "\u00a0x", false),
                row("[a\\S]x", "ax", true),
                row("[a\\S]x", "bx", true),
                row("[a\\S]x", "Ax", true),
                row("[a\\S]x", "1x", true),
                row("[a\\S]x", "_x", true),
                row("[a\\S]x", ".x", true),
                row("[a\\S]x", " x", false),
                row("[a\\S]x", "\tx", false),
                row("[a\\S]x", "\013x", true),
                row("[a\\S]x", "\u00a0x", true),
                row("[^a\\S]x", "ax", false),
                row("[^a\\S]x", "bx", false),
                row("[^a\\S]x", "Ax", false),
                row("[^a\\S]x", "1x", false),
                row("[^a\\S]x", "_x", false),
                row("[^a\\S]x", ".x", false),
                row("[^a\\S]x", " x", true),
                row("[^a\\S]x", "\tx", true),
                row("[^a\\S]x", "\013x", false),
                row("[^a\\S]x", "\u00a0x", false),
                row("[^a\\s]x", "ax", false),
                row("[^a\\s]x", "bx", true),
                row("[^a\\s]x", "Ax", true),
                row("[^a\\s]x", "1x", true),
                row("[^a\\s]x", "_x", true),
                row("[^a\\s]x", ".x", true),
                row("[^a\\s]x", " x", false),
                row("[^a\\s]x", "\tx", false),
                row("[^a\\s]x", "\013x", true),
                row("[^a\\s]x", "\u00a0x", true),
                row("[\\s]x", "ax", false),
                row("[\\s]x", "bx", false),
                row("[\\s]x", "Ax", false),
                row("[\\s]x", "1x", false),
                row("[\\s]x", "_x", false),
                row("[\\s]x", ".x", false),
                row("[\\s]x", " x", true),
                row("[\\s]x", "\tx", true),
                row("[\\s]x", "\013x", false),
                row("[\\s]x", "\u00a0x", false),
                row("\\sx", "ax", false),
                row("\\sx", "bx", false),
                row("\\sx", "Ax", false),
                row("\\sx", "1x", false),
                row("\\sx", "_x", false),
                row("\\sx", ".x", false),
                row("\\sx", " x", true),
                row("\\sx", "\tx", true),
                row("\\sx", "\013x", false),
                row("\\sx", "\u00a0x", false),
                row("\\Sx", "ax", true),
                row("\\Sx", "bx", true),
                row("\\Sx", "Ax", true),
                row("\\Sx", "1x", true),
                row("\\Sx", "_x", true),
                row("\\Sx", ".x", true),
                row("\\Sx", " x", false),
                row("\\Sx", "\tx", false),
                row("\\Sx", "\013x", true),
                row("\\Sx", "\u00a0x", true)
        );
    }

    // Cases where Go's regexp and glob syntax differ from Java's, as moby/patternmatcher v0.6.1
    // decides them.
    static Stream<Arguments> goSyntaxCases() {
        return Stream.of(
                row("a{01}*", "a{01}x", true),
                row("a{1,02}*", "a{1,02}x", true),
                row("*^{2}x", "x", true),
                row("*\\b{2}x", "x", true),
                row("a\\x{D800}*", "a", false),
                row("[\\x{D800}a]", "a", true),
                row("[^\\x{D800}]", "a", true),
                row("a*\\", "ab", false),
                row("x\n/!keep", "keep", false),
                row("*\n/!keep", "keep", false),
                row("*\n/!keep", "other", true),
                row("/ a", "a", true),
                row("a{1001}", "a{1001}", true)
        );
    }

    private DockerIgnore load(Path contextDir, String rules) throws IOException {
        Path path = contextDir.resolve(".dockerignore");
        Files.write(path, rules.getBytes(StandardCharsets.UTF_8));
        DockerIgnore dockerignore = DockerIgnore.load(path);
        assertThat(dockerignore).isNotNull();
        return dockerignore;
    }

    private List<String> archiveNames(DockerIgnore dockerignore, Path source) throws IOException {
        List<String> names = new ArrayList<>();
        for (Path entry : dockerignore.contextEntries(source)) {
            names.add(entry.equals(source) ? "ctx" : "ctx/" + source.relativize(entry).toString().replace('\\', '/'));
        }
        return names;
    }

    private static void write(Path path, String content) throws IOException {
        Files.createDirectories(path.getParent());
        Files.write(path, content.getBytes(StandardCharsets.UTF_8));
    }

    @ParameterizedTest
    @MethodSource({"dockerCases", "negatedClassCases", "goSyntaxCases"})
    void matchesLikeDocker(String rules, String path, boolean excluded) throws IOException {
        assertThat(load(dir, rules).excludes(path)).isEqualTo(excluded);
    }

    // Docker fails the build on each of these, so uploading the rest would fail open.
    @ParameterizedTest
    @ValueSource(strings = {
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
                "[[:toString:]]"
    })
    void rejectsPatternsDockerRejects(String rule) throws IOException {
        Path path = dir.resolve(".dockerignore");
        Files.write(path, ("*.log\n" + rule + "\n").getBytes(StandardCharsets.UTF_8));

        assertThatThrownBy(() -> DockerIgnore.load(path))
                .isInstanceOf(DaytonaException.class)
                .hasMessageContaining(".dockerignore:2: invalid pattern");
    }

    @ParameterizedTest
    @ValueSource(strings = {"constructor", "^constructor", "toString", "^foo"})
    void rejectsUnknownClassNames(String name) throws IOException {
        Path path = dir.resolve(".dockerignore");
        Files.write(path, ("[[:" + name + ":]]\n").getBytes(StandardCharsets.UTF_8));

        assertThatThrownBy(() -> DockerIgnore.load(path))
                .hasMessageContaining("unsupported character class [:" + name + ":]");
    }

    @Test
    void rejectsUnicodeClasses() throws IOException {
        // Docker accepts \p{Lu}, but Java's Unicode tables are not Go's, so it is not supported.
        Path path = dir.resolve(".dockerignore");
        Files.write(path, "\\p{Lu}*\n".getBytes(StandardCharsets.UTF_8));

        assertThatThrownBy(() -> DockerIgnore.load(path)).hasMessageContaining("unsupported escape \\p");
    }

    @Test
    void rejectsPatternsThatAreNotUtf8() throws IOException {
        Path path = dir.resolve(".dockerignore");
        Files.write(path, new byte[] {'#', (byte) 0xff, '\n', 'a', (byte) 0xff, '\n'});

        assertThatThrownBy(() -> DockerIgnore.load(path)).hasMessageContaining(".dockerignore:2: invalid pattern");
    }

    @Test
    void treatsABackslashAsASeparatorOnWindows() {
        List<?> windows = DockerIgnore.parse("build\\out\n".getBytes(StandardCharsets.UTF_8), ".dockerignore", true);
        assertThat(windows).hasSize(1);
        // Elsewhere it is an escape, and "\o" is one Go's regexp rejects.
        assertThatThrownBy(() -> DockerIgnore.parse("build\\out\n".getBytes(StandardCharsets.UTF_8), ".dockerignore", false))
                .hasMessageContaining(".dockerignore:1: invalid pattern");
    }

    @Test
    void neverExcludesTheContextRoot() throws IOException {
        assertThat(load(dir, "**").excludes(".")).isFalse();
    }

    @Test
    void loadsAMissingOrEmptyDockerignoreAsNull() throws IOException {
        Path path = dir.resolve(".dockerignore");
        assertThat(DockerIgnore.load(null)).isNull();
        assertThat(DockerIgnore.load(path)).isNull();
        assertThat(DockerIgnore.load(dir)).isNull();
        Files.write(path, "# nothing\n\n".getBytes(StandardCharsets.UTF_8));
        assertThat(DockerIgnore.load(path)).isNull();
    }

    @Test
    void doesNotFilterPathsOutsideTheContext() throws IOException {
        Path context = Files.createDirectories(dir.resolve("ctx"));
        Path outside = dir.resolve("elsewhere.txt");
        write(outside, "outside");
        DockerIgnore dockerignore = load(context, "*\n");

        assertThat(dockerignore.relative(outside)).isNull();
        assertThat(archiveNames(dockerignore, outside)).containsExactly("ctx");
    }

    @Test
    void skipsExcludedEntriesInArchiveOrder() throws IOException {
        write(dir.resolve("src/deep/b.py"), "b");
        write(dir.resolve("src/a.pyc"), "a");
        write(dir.resolve("a.pyc"), "a");
        write(dir.resolve("app.py"), "app");
        DockerIgnore dockerignore = load(dir, "*.pyc\n");

        assertThat(archiveNames(dockerignore, dir)).containsExactly(
                "ctx", "ctx/.dockerignore", "ctx/app.py", "ctx/src", "ctx/src/a.pyc", "ctx/src/deep", "ctx/src/deep/b.py");
    }

    @Test
    void bringsTheExcludedParentsOfAReincludedFile() throws IOException {
        write(dir.resolve(".venv/lib/keep.txt"), "keep");
        write(dir.resolve(".venv/lib/sub/keep.txt"), "keep");
        write(dir.resolve(".venv/python3"), "host interpreter");
        DockerIgnore dockerignore = load(dir, ".venv\n!.venv/lib/keep.txt\n!.venv/lib/sub/keep.txt\n");

        assertThat(archiveNames(dockerignore, dir)).containsExactly(
                "ctx", "ctx/.dockerignore", "ctx/.venv", "ctx/.venv/lib", "ctx/.venv/lib/keep.txt",
                "ctx/.venv/lib/sub", "ctx/.venv/lib/sub/keep.txt");
    }

    @Test
    void leavesOutAnExcludedSourceEntirely() throws IOException {
        write(dir.resolve(".venv/bin/python3"), "host interpreter");
        DockerIgnore dockerignore = load(dir, ".venv\n");

        assertThat(archiveNames(dockerignore, dir.resolve(".venv"))).isEmpty();
        assertThat(archiveNames(dockerignore, dir.resolve(".venv/bin/python3"))).isEmpty();
    }

    @Test
    void matchesANestedSourceWithTheRulesOfItsParents() throws IOException {
        write(dir.resolve("d/keep"), "keep");
        write(dir.resolve("d/other"), "other");
        write(dir.resolve("d/sub/keep"), "keep");
        DockerIgnore reapplied = load(dir, "d\n!d/keep\nd\n");

        assertThat(archiveNames(reapplied, dir.resolve("d"))).containsExactly("ctx", "ctx/keep");
        assertThat(archiveNames(reapplied, dir.resolve("d/keep"))).containsExactly("ctx");
        assertThat(archiveNames(load(dir, "d\n"), dir.resolve("d/sub/keep"))).isEmpty();
    }

    @Test
    void doesNotWalkAnExcludedDirectoryWithoutExceptions() throws IOException {
        Path modules = dir.resolve("node_modules");
        write(modules.resolve("pkg/index.js"), "js");
        DockerIgnore dockerignore = load(dir, "node_modules\n!keep.txt\n");
        assumeTrue(modules.toFile().setReadable(false, false) && !Files.isReadable(modules),
                "requires directory permissions to be enforced");
        try {
            // An unreadable directory fails the walk if it is ever listed.
            assertThat(archiveNames(dockerignore, dir)).containsExactly("ctx", "ctx/.dockerignore");
        } finally {
            modules.toFile().setReadable(true, false);
        }
    }

    @Test
    void keepsSymlinksAsLinksAndDoesNotFollowThem() throws IOException {
        Path outside = dir.resolve("outside");
        write(outside.resolve("secret.txt"), "secret");
        Path context = Files.createDirectories(dir.resolve("ctx"));
        try {
            Files.createSymbolicLink(context.resolve("link"), outside);
        } catch (UnsupportedOperationException | IOException e) {
            assumeTrue(false, "symlinks are not available");
        }
        DockerIgnore dockerignore = load(context, "*.log\n");

        assertThat(archiveNames(dockerignore, context)).containsExactly("ctx", "ctx/.dockerignore", "ctx/link");
        assertThat(archiveNames(dockerignore, context.resolve("link"))).containsExactly("ctx");
    }
}
