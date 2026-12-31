// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import org.apache.commons.compress.archivers.tar.TarArchiveEntry;
import org.apache.commons.compress.archivers.tar.TarArchiveInputStream;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.extension.ExtendWith;
import org.junit.jupiter.api.io.TempDir;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.Arguments;
import org.junit.jupiter.params.provider.MethodSource;
import org.junit.jupiter.params.provider.ValueSource;
import org.mockito.Mock;
import org.mockito.junit.jupiter.MockitoExtension;
import org.mockito.junit.jupiter.MockitoSettings;
import org.mockito.quality.Strictness;
import software.amazon.awssdk.core.sync.RequestBody;
import software.amazon.awssdk.services.s3.S3Client;
import software.amazon.awssdk.services.s3.model.HeadObjectRequest;
import software.amazon.awssdk.services.s3.model.NoSuchKeyException;
import software.amazon.awssdk.services.s3.model.PutObjectRequest;
import software.amazon.awssdk.services.s3.model.PutObjectResponse;

import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.stream.Stream;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.when;

/**
 * {@code .dockerignore} rules apply to a {@code COPY} source reached through a linked directory: a
 * source is matched by its path with the links in its parent directories resolved, as well as by
 * the path it is written with, and left out of the archive and the hash when either is excluded. A
 * link that is itself the source, or an entry of a walked directory, stays a link.
 */
@ExtendWith(MockitoExtension.class)
@MockitoSettings(strictness = Strictness.LENIENT)
class BuildContextLinksTest {

    private static final String MARKER = "EXCLUDED-MARKER";

    @Mock
    private S3Client s3;

    private final List<Map<String, String>> archives = new ArrayList<>();

    /** A directory made under CASE_INSENSITIVE_TEST_DIR, removed after each test. */
    private Path caseScratch;

    @AfterEach
    void removeCaseScratch() throws IOException {
        if (caseScratch == null) {
            return;
        }
        try (Stream<Path> walk = Files.walk(caseScratch)) {
            List<Path> paths = new ArrayList<>();
            walk.forEach(paths::add);
            Collections.reverse(paths);
            for (Path path : paths) {
                Files.deleteIfExists(path);
            }
        }
        caseScratch = null;
    }

    /** Every entry of the uploaded archives: file content, {@code -> target} for a link. */
    private static final class Built {
        final Map<String, String> entries = new LinkedHashMap<>();
        final List<String> hashes = new ArrayList<>();

        List<String> leaked() {
            List<String> leaked = new ArrayList<>();
            entries.forEach((name, content) -> {
                if (content.contains(MARKER)) {
                    leaked.add(name);
                }
            });
            return leaked;
        }

        List<String> links() {
            List<String> links = new ArrayList<>();
            entries.forEach((name, content) -> {
                if (content.startsWith("-> ")) {
                    links.add(name.replaceAll("/$", ""));
                }
            });
            return links;
        }
    }

    private static void write(Path path, String content) throws IOException {
        Files.createDirectories(path.getParent());
        Files.writeString(path, content);
    }

    private static void link(Path link, String target) throws IOException {
        Files.createDirectories(link.getParent());
        Files.createSymbolicLink(link, Path.of(target));
    }

    /** Excluded files, kept files and the links alias_root -> . and alias_sec -> secrets. */
    private static Path issueTree(Path root) throws IOException {
        Files.createDirectories(root);
        ObjectStorageTest.assumeSymlinksSupported(root);
        Path context = root.resolve("ctx");
        write(context.resolve(".dockerignore"), ".env\n.git\n*.pem\ncreds/\n**/secrets\n");
        write(context.resolve(".env"), MARKER + " env");
        write(context.resolve("prod.pem"), MARKER + " pem");
        write(context.resolve("creds/key.txt"), MARKER + " creds");
        write(context.resolve(".git/config"), MARKER + " git");
        write(context.resolve("secrets/token.txt"), MARKER + " token");
        write(context.resolve("app.py"), "kept app");
        write(context.resolve(".kept"), "kept dotfile");
        link(context.resolve("alias_root"), ".");
        link(context.resolve("alias_sec"), "secrets");
        write(root.resolve("outside/x.txt"), "outside");
        link(context.resolve("alias_out"), "../outside");
        return context;
    }

    /** A subdirectory services/foo/assets that is a link to the context root, or a plain one. */
    private static Path globTree(Path root, String rules, boolean linked) throws IOException {
        Files.createDirectories(root);
        ObjectStorageTest.assumeSymlinksSupported(root);
        Path context = root.resolve("ctx");
        write(context.resolve(".dockerignore"), rules);
        write(context.resolve("prod.pem"), MARKER + " pem");
        write(context.resolve("creds/key.txt"), MARKER + " creds");
        write(context.resolve("app.py"), "kept app");
        if (linked) {
            link(context.resolve("services/foo/assets"), "../..");
        } else {
            write(context.resolve("services/foo/assets/logo.svg"), "kept logo");
        }
        return context;
    }

    /** Archives and hashes every context source of the image as a snapshot build uploads it. */
    private Built build(Path context, String source, boolean strict) throws IOException {
        Path dockerfile = context.resolve("Dockerfile");
        Files.writeString(dockerfile, "FROM alpine\nCOPY " + source + " /app/\n");
        Image image = Image.fromDockerfile(dockerfile.toString(), strict);

        when(s3.headObject(any(HeadObjectRequest.class))).thenThrow(NoSuchKeyException.builder().build());
        when(s3.putObject(any(PutObjectRequest.class), any(RequestBody.class))).thenAnswer(invocation -> {
            archives.add(readTar(invocation.getArgument(1, RequestBody.class).contentStreamProvider().newStream()));
            return PutObjectResponse.builder().build();
        });
        archives.clear();
        Built built = new Built();
        try (ObjectStorage storage = new ObjectStorage(s3, "bucket")) {
            for (Image.Context c : image.getContexts()) {
                built.hashes.add(storage.upload(Path.of(c.getSourcePath()), "org-1", c.getArchivePath(),
                        Path.of(c.getDockerignorePath())));
            }
        }
        archives.forEach(built.entries::putAll);
        return built;
    }

    @ParameterizedTest
    @MethodSource("linkedSources")
    void sourceThroughALinkedDirectoryIsMatchedByItsResolvedPath(String source, boolean strict, @TempDir Path dir)
            throws IOException {
        assertThat(build(issueTree(dir), source, strict).leaked()).isEmpty();
    }

    static Stream<Arguments> linkedSources() {
        return Stream.of("alias_root/.env", "alias_root/prod.pem", "alias_root/creds", "alias_root/.git",
                        "alias_root/.*", "alias_sec/token.txt")
                .flatMap(source -> Stream.of(Arguments.of(source, false), Arguments.of(source, true)));
    }

    @ParameterizedTest
    @ValueSource(booleans = {false, true})
    void excludedSourceThroughALinkIsNotHashed(boolean strict, @TempDir Path dir) throws IOException {
        Path context = issueTree(dir);
        List<String> before = build(context, "alias_root/.env", strict).hashes;

        write(context.resolve(".env"), MARKER + " changed");

        assertThat(build(context, "alias_root/.env", strict).hashes).isEqualTo(before);
    }

    @ParameterizedTest
    @ValueSource(booleans = {false, true})
    void keptFilesThroughALinkAreUnchanged(boolean strict, @TempDir Path dir) throws IOException {
        Path context = issueTree(dir);

        assertThat(build(context, "alias_root/app.py", strict).entries).containsValue("kept app").hasSize(1);
        Built dotfiles = build(context, "alias_root/.*", strict);
        assertThat(dotfiles.leaked()).isEmpty();
        assertThat(dotfiles.entries).containsValue("kept dotfile");
    }

    @ParameterizedTest
    @MethodSource("directSources")
    void directCopyOfAnExcludedPathArchivesNothing(String source, boolean strict, @TempDir Path dir)
            throws IOException {
        assertThat(build(issueTree(dir), source, strict).entries).isEmpty();
    }

    static Stream<Arguments> directSources() {
        return Stream.of(".env", "prod.pem", "creds", ".git", "secrets/token.txt")
                .flatMap(source -> Stream.of(Arguments.of(source, false), Arguments.of(source, true)));
    }

    @ParameterizedTest
    @MethodSource("linkSources")
    void linksStayLinkEntries(String source, List<String> expected, @TempDir Path dir) throws IOException {
        for (boolean strict : new boolean[] {false, true}) {
            Built built = build(issueTree(dir.resolve(String.valueOf(strict))), source, strict);
            assertThat(built.leaked()).isEmpty();
            for (String name : expected) {
                assertThat(built.links()).anyMatch(link -> link.endsWith(name));
            }
        }
    }

    static Stream<Arguments> linkSources() {
        return Stream.of(
                Arguments.of(".", List.of("alias_root", "alias_sec")),
                Arguments.of("alias_root", List.of("alias_root")),
                Arguments.of("alias_sec/", List.of("alias_sec")));
    }

    @Test
    void sourceResolvingOutsideTheContextIsRefusedWhenStrict(@TempDir Path dir) throws IOException {
        Path context = issueTree(dir);
        Path dockerfile = context.resolve("Dockerfile");
        Files.writeString(dockerfile, "FROM alpine\nCOPY alias_out/x.txt /app/\n");

        assertThatThrownBy(() -> Image.fromDockerfile(dockerfile.toString(), true))
                .hasMessageContaining("outside the build context");
    }

    @ParameterizedTest
    @ValueSource(strings = {"packages/app/.env\n", "packages/*/.env\n", "node_modules\n", "**/.env\n"})
    void workspaceLinkIsMatchedByEitherName(String rules, @TempDir Path dir) throws IOException {
        ObjectStorageTest.assumeSymlinksSupported(dir);
        Path context = dir.resolve("ctx");
        write(context.resolve(".dockerignore"), rules);
        write(context.resolve("packages/app/.env"), MARKER + " env");
        write(context.resolve("packages/app/index.js"), "kept index");
        link(context.resolve("node_modules/app"), "../packages/app");

        for (boolean strict : new boolean[] {false, true}) {
            assertThat(build(context, "node_modules/app/.env", strict).leaked()).isEmpty();
        }
        assertThat(build(context, "packages/app/index.js", false).entries).containsValue("kept index");
    }

    @ParameterizedTest
    @MethodSource("globCases")
    void globBelowADirectoryLinkedToTheRoot(String name, String rules, boolean linked, String source,
            @TempDir Path dir) throws IOException {
        for (boolean strict : new boolean[] {false, true}) {
            Built built = build(globTree(dir.resolve(String.valueOf(strict)), rules, linked), source, strict);
            assertThat(built.leaked()).as(name).isEmpty();
            if (name.equals("G3") || name.equals("G4")) {
                assertThat(built.links()).as(name).isNotEmpty();
            }
            if (name.equals("G1") || name.equals("G2")) {
                assertThat(built.entries).as(name).containsValue("kept app");
            }
            if (name.equals("G0")) {
                assertThat(built.entries).as(name).containsValue("kept logo");
            }
        }
    }

    static Stream<Arguments> globCases() {
        return Stream.of(
                Arguments.of("G0", "*.pem\ncreds/\n", false, "services/foo/assets/*"),
                Arguments.of("G1", "*.pem\ncreds/\n", true, "services/foo/assets/*"),
                Arguments.of("G2", "**/*.pem\n**/creds\n", true, "services/foo/assets/*"),
                Arguments.of("G3", "*.pem\ncreds/\n", true, "services/foo/assets"),
                Arguments.of("G4", "*.pem\ncreds/\n", true, "services/foo/"));
    }

    /**
     * A directory whose entries are found in any case: the temp directory on macOS and Windows, or
     * one under CASE_INSENSITIVE_TEST_DIR (for example a tmpfs mounted with casefold).
     */
    private Path caseInsensitiveDir(Path dir) throws IOException {
        List<Path> candidates = new ArrayList<>(List.of(dir));
        String base = System.getenv("CASE_INSENSITIVE_TEST_DIR");
        if (base != null && !base.isEmpty()) {
            caseScratch = Files.createTempDirectory(Path.of(base), "java-");
            candidates.add(0, caseScratch);
        }
        for (Path candidate : candidates) {
            Files.writeString(candidate.resolve("probe"), "");
            boolean found = Files.exists(candidate.resolve("PROBE"));
            Files.delete(candidate.resolve("probe"));
            if (found) {
                return candidate;
            }
        }
        org.junit.jupiter.api.Assumptions.assumeTrue(false, "no case-insensitive directory available");
        return dir;
    }

    @ParameterizedTest
    @ValueSource(strings = {".ENV", "SECRETS/token.txt", "SECRETS", "Secrets/Token.txt"})
    void sourceWrittenInAnotherCaseIsMatchedByItsOnDiskName(String source, @TempDir Path dir) throws IOException {
        Path context = caseInsensitiveDir(dir).resolve("ctx-" + source.replace('/', '_').replace('.', '_'));
        write(context.resolve(".dockerignore"), ".env\nsecrets/\n");
        write(context.resolve(".env"), MARKER + " env");
        write(context.resolve("secrets/token.txt"), MARKER + " token");

        for (boolean strict : new boolean[] {false, true}) {
            assertThat(build(context, source, strict).entries).as(source).isEmpty();
        }
    }

    @ParameterizedTest
    @ValueSource(strings = {"Proj", "proj"})
    void linkThatSpellsTheContextInAnotherCaseIsMatchedInsideIt(String written, @TempDir Path dir) throws IOException {
        Path base = caseInsensitiveDir(dir);
        Path context = base.resolve("Proj");
        write(context.resolve(".dockerignore"), ".env\nsecrets/\n");
        write(context.resolve(".env"), MARKER + " env");
        write(context.resolve("secrets/token.txt"), MARKER + " token");
        write(context.resolve("app.py"), "kept app");
        link(context.resolve("rel_upper"), "../PROJ/secrets");
        Files.createSymbolicLink(context.resolve("abs_alias"), base.resolve("PROJ"));

        // The links resolve inside the context, so strict context checks accept them.
        for (boolean strict : new boolean[] {false, true}) {
            for (String source : List.of("rel_upper/token.txt", "abs_alias/.env", "abs_alias/secrets")) {
                assertThat(build(base.resolve(written), source, strict).entries).as(source).isEmpty();
            }
            assertThat(build(base.resolve(written), "abs_alias/app.py", strict).entries).containsValue("kept app");
        }
    }

    @Test
    void danglingLinkWrittenInAnotherCaseGetsItsOnDiskName(@TempDir Path dir) throws IOException {
        Path context = caseInsensitiveDir(dir).resolve("ctx");
        write(context.resolve(".dockerignore"), "dangling\n");
        link(context.resolve("dangling"), "missing-target");
        DockerIgnore dockerignore = DockerIgnore.load(context.resolve(".dockerignore"));

        assertThat(dockerignore.relative(context.resolve("DANGLING"))).isEqualTo("dangling");
    }

    @Test
    void unusableFileIdsNeverMakeTwoDirectoriesTheSame(@TempDir Path dir) throws IOException {
        Path context = dir.resolve("ctx");
        Files.createDirectories(context.resolve("sub"));
        Files.createDirectories(dir.resolve("outside"));
        DockerIgnore.IdentityReader real = DockerIgnore.identityReader;
        try {
            for (long fileId : new long[] {0L, -1L}) {
                // Every file reports fileId on device 0, as a file system without usable IDs does.
                DockerIgnore.identityReader = (path, follow) -> new long[] {0L, fileId};
                boolean windows = File.separatorChar == '\\';
                if (fileId == -1L && !windows) {
                    continue;
                }
                assertThat(DockerIgnore.relativeBySameFile(dir.resolve("outside").resolve("x"), context)).isNull();
                // The paths themselves still decide.
                assertThat(DockerIgnore.relativeBySameFile(context.resolve("sub").resolve("x"), context))
                        .isEqualTo("sub/x");
            }
        } finally {
            DockerIgnore.identityReader = real;
        }
    }

    @Test
    void onDiskSpellingIsFoundWhenFileIdsAreUnusable(@TempDir Path dir) throws IOException {
        Path context = caseInsensitiveDir(dir).resolve("ctx");
        write(context.resolve(".dockerignore"), "secrets/\n");
        write(context.resolve("secrets/token.txt"), MARKER + " token");
        DockerIgnore dockerignore = DockerIgnore.load(context.resolve(".dockerignore"));
        DockerIgnore.IdentityReader real = DockerIgnore.identityReader;
        try {
            DockerIgnore.identityReader = (path, follow) -> new long[] {0L, 0L};
            assertThat(dockerignore.relative(context.resolve("SECRETS").resolve("token.txt"))).isEqualTo("secrets/token.txt");
            assertThat(dockerignore.relative(context.resolve("Secrets"))).isEqualTo("secrets");
        } finally {
            DockerIgnore.identityReader = real;
        }
    }

    @Test
    void zeroAndAllOnesOnWindowsAreUnusableFileIds() {
        assertThat(DockerIgnore.isKnownFileId(0L, false)).isFalse();
        assertThat(DockerIgnore.isKnownFileId(-1L, false)).isTrue();
        assertThat(DockerIgnore.isKnownFileId(-1L, true)).isFalse();
        assertThat(DockerIgnore.isKnownFileId(42L, true)).isTrue();
    }

    @Test
    void relativeKeepsAContextReachedThroughALink(@TempDir Path dir) throws IOException {
        ObjectStorageTest.assumeSymlinksSupported(dir);
        Path real = dir.resolve("real");
        write(real.resolve(".dockerignore"), ".env\n");
        write(real.resolve(".env"), "env");
        Path linked = dir.resolve("linked");
        Files.createSymbolicLink(linked, real);
        DockerIgnore dockerignore = DockerIgnore.load(linked.resolve(".dockerignore"));

        assertThat(dockerignore.relative(linked)).isEqualTo(".");
        assertThat(dockerignore.relative(linked.resolve(".env"))).isEqualTo(".env");
    }

    private static Map<String, String> readTar(InputStream stream) throws IOException {
        Map<String, String> entries = new LinkedHashMap<>();
        try (TarArchiveInputStream tar = new TarArchiveInputStream(stream)) {
            TarArchiveEntry entry;
            while ((entry = tar.getNextEntry()) != null) {
                if (entry.isSymbolicLink()) {
                    entries.put(entry.getName(), "-> " + entry.getLinkName());
                } else {
                    entries.put(entry.getName(), entry.isDirectory() ? "" : new String(tar.readAllBytes(), StandardCharsets.UTF_8));
                }
            }
        }
        return entries;
    }
}
