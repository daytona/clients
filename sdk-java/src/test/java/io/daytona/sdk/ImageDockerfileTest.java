// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaNotFoundException;
import org.apache.commons.compress.archivers.tar.TarArchiveEntry;
import org.apache.commons.compress.archivers.tar.TarArchiveInputStream;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.extension.ExtendWith;
import org.junit.jupiter.api.io.TempDir;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.ValueSource;
import org.mockito.Mock;
import org.mockito.junit.jupiter.MockitoExtension;
import software.amazon.awssdk.core.sync.RequestBody;
import software.amazon.awssdk.services.s3.S3Client;
import software.amazon.awssdk.services.s3.model.HeadObjectRequest;
import software.amazon.awssdk.services.s3.model.HeadObjectResponse;
import software.amazon.awssdk.services.s3.model.NoSuchKeyException;
import software.amazon.awssdk.services.s3.model.PutObjectRequest;
import software.amazon.awssdk.services.s3.model.PutObjectResponse;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.time.Duration;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicReference;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.junit.jupiter.api.Assertions.assertTimeoutPreemptively;
import static org.junit.jupiter.api.Assumptions.assumeTrue;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.lenient;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;

@ExtendWith(MockitoExtension.class)
class ImageDockerfileTest {
    @TempDir
    Path dir;

    @Mock
    private S3Client s3;

    private static void write(Path path, String content) throws IOException {
        Files.createDirectories(path.getParent());
        Files.write(path, content.getBytes(StandardCharsets.UTF_8));
    }

    private Path dockerfile(Path path, String content) throws IOException {
        write(path, content);
        return path;
    }

    private static List<String> archivePaths(Image image) {
        List<String> paths = new ArrayList<>();
        for (Image.Context context : image.getContexts()) {
            paths.add(context.getArchivePath());
        }
        return paths;
    }

    /** Makes every object missing and records the archive of the last upload. */
    private AtomicReference<byte[]> captureUploads() {
        AtomicReference<byte[]> uploaded = new AtomicReference<>();
        lenient().when(s3.headObject(any(HeadObjectRequest.class)))
                .thenThrow(NoSuchKeyException.builder().statusCode(404).build());
        lenient().when(s3.putObject(any(PutObjectRequest.class), any(RequestBody.class))).thenAnswer(invocation -> {
            try (InputStream in = invocation.getArgument(1, RequestBody.class).contentStreamProvider().newStream()) {
                uploaded.set(in.readAllBytes());
            }
            return PutObjectResponse.builder().build();
        });
        return uploaded;
    }

    private static Map<String, TarArchiveEntry> tarEntries(byte[] archive) throws IOException {
        Map<String, TarArchiveEntry> entries = new LinkedHashMap<>();
        try (TarArchiveInputStream tar = new TarArchiveInputStream(new java.io.ByteArrayInputStream(archive))) {
            TarArchiveEntry entry;
            while ((entry = tar.getNextEntry()) != null) {
                entries.put(entry.getName(), entry);
            }
        }
        return entries;
    }

    private static List<String> tarNames(byte[] archive) throws IOException {
        List<String> names = new ArrayList<>();
        for (String name : tarEntries(archive).keySet()) {
            names.add(name.endsWith("/") ? name.substring(0, name.length() - 1) : name);
        }
        return names;
    }

    private String upload(ObjectStorage storage, Path source, String base, Path dockerignore) {
        return storage.upload(source, "org", base, dockerignore);
    }

    private Path makeContext() throws IOException {
        Path context = dir.resolve("env");
        write(context.resolve(".venv/bin/python3"), "host interpreter");
        write(context.resolve("src/app.py"), "print(1)");
        write(context.resolve("debug.log"), "log");
        return context;
    }

    @Test
    void fromDockerfileReadsTheDockerfileAndItsCopySources() throws IOException {
        write(dir.resolve("app.py"), "print('hello')");
        String content = "FROM python:3.12\nCOPY . /app\n";
        Path path = dockerfile(dir.resolve("Dockerfile"), content);

        Image image = Image.fromDockerfile(path.toString());

        assertThat(image.getDockerfile()).isEqualTo(content);
        assertThat(image.getContexts()).containsExactly(new Image.Context(
                dir.toAbsolutePath().normalize().toString(), ".", dir.resolve(".dockerignore").toAbsolutePath().toString()));
    }

    @Test
    void fromDockerfilePrefersTheDockerfileSpecificDockerignore() throws IOException {
        write(dir.resolve(".dockerignore"), ".venv\n");
        write(dir.resolve("app.Dockerfile.dockerignore"), "*.log\n");
        Path path = dockerfile(dir.resolve("app.Dockerfile"), "FROM python:3.12\nCOPY . /app\n");

        Image image = Image.fromDockerfile(path.toString());

        assertThat(image.getContexts()).singleElement().extracting(Image.Context::getDockerignorePath)
                .isEqualTo(dir.resolve("app.Dockerfile.dockerignore").toAbsolutePath().toString());
    }

    @Test
    void localAdditionsStayUnfiltered(@TempDir Path other) throws IOException {
        write(other.resolve("app.py"), "print(1)");

        Image image = Image.base("python:3.12").addLocalFile(other.resolve("app.py").toString(), "/app/app.py");

        assertThat(image.getContexts()).singleElement().extracting(Image.Context::getDockerignorePath).isNull();
    }

    @Test
    void contextsWithoutADockerignoreKeepTheirEqualityAndHash() {
        Image.Context legacy = new Image.Context("/src", "src");

        assertThat(legacy).isEqualTo(new Image.Context("/src", "src", null));
        assertThat(legacy.hashCode()).isEqualTo(java.util.Objects.hash("/src", "src"));
        assertThat(legacy.toString()).isEqualTo("Context{sourcePath='/src', archivePath='src'}");
    }

    @Test
    void fromDockerfileParsesCopyForms() throws IOException {
        String[][] cases = {
                {"FROM python:3.12\nCOPY [\"a.txt\", \"dir with space/b.txt\", \"/app/\"]\n", "a.txt,dir with space/b.txt"},
                {"FROM python:3.12\nCOPY a.txt \\\n    b.txt \\\n    /app/\n", "a.txt,b.txt"},
                {"FROM python:3.12\nCOPY \"unterminated /app/\n", ""},
                {"FROM python:3.12\nCOPY a.txt \\\n    # a comment inside the instruction\n    /app/\n", "a.txt"},
                {"FROM python:3.12\nCOPY a.txt \\\n\n    /app/\n", "a.txt"},
                {"FROM python:3.12\n# see C:\\\nCOPY a.txt /app/\n", "a.txt"},
                {"FROM python:3.12\nCOPY --link a.txt /app/\n", "a.txt"},
                {"FROM python:3.12\nCOPY --chown=1000:1000 --link [\"a.txt\", \"/app/\"]\n", "a.txt"},
                {"FROM python:3.12\nCOPY --from=build /out /app/\n", ""},
                {"FROM python:3.12\nCOPY <<EOF /app/a.txt\nhello\nEOF\n", ""},
                {"FROM python:3.12\ncopy 'dir with space/b.txt' \"a.txt\" /app/\n", "dir with space/b.txt,a.txt"},
                {"FROM python:3.12\nCOPY *.txt /app/\n", "a.txt,b.txt"},
        };
        write(dir.resolve("a.txt"), "a");
        write(dir.resolve("b.txt"), "b");
        write(dir.resolve("dir with space/b.txt"), "b");
        for (String[] testCase : cases) {
            Path path = dockerfile(dir.resolve("Dockerfile"), testCase[0]);

            List<String> expected = testCase[1].isEmpty() ? List.of() : List.of(testCase[1].split(","));
            assertThat(archivePaths(Image.fromDockerfile(path.toString()))).as(testCase[0]).isEqualTo(expected);
        }
    }

    @Test
    void fromDockerfileArchivesAnAbsoluteSourceAtItsPath(@TempDir Path other) throws IOException {
        Path outside = other.resolve("secret.txt").toAbsolutePath();
        write(outside, "credential");
        Path path = dockerfile(dir.resolve("Dockerfile"), "FROM python:3.12\nCOPY " + outside + " /app/\n");

        Image image = Image.fromDockerfile(path.toString());

        assertThat(image.getContexts()).singleElement().satisfies(context -> {
            assertThat(context.getSourcePath()).isEqualTo(outside.toString());
            assertThat(context.getArchivePath()).isEqualTo(outside.toString().substring(1));
        });
    }

    @Test
    void fromDockerfileReadsASourceOutsideTheContextByDefault() throws IOException {
        write(dir.resolve("secret.txt"), "credential");
        Path path = dockerfile(dir.resolve("repo/Dockerfile"), "FROM python:3.12\nCOPY ../secret.txt /app/\n");

        Image image = Image.fromDockerfile(path.toString());

        assertThat(image.getContexts()).singleElement().extracting(Image.Context::getSourcePath)
                .isEqualTo(dir.resolve("secret.txt").toAbsolutePath().toString());
    }

    @ParameterizedTest
    @ValueSource(strings = {
            "COPY ../secret.txt /app/",
            "COPY /nonexistent/secret.txt /app/",
            "COPY ../nope.txt /app/",
            "COPY \"..\\\\secret.txt\" /app/",
            "COPY \"\\\\foo\" /app/",
            "COPY \"C:\\\\x\" /app/",
            "COPY \"..\\\\..\\\\x\" /app/",
            "COPY dirlink/secret.txt /app/",
    })
    void fromDockerfileRejectsSourcesOutsideTheContextWhenStrict(String instruction) throws IOException {
        write(dir.resolve("secret.txt"), "credential");
        write(dir.resolve("outside/secret.txt"), "credential");
        Path path = dockerfile(dir.resolve("repo/Dockerfile"), "FROM python:3.12\n" + instruction + "\n");
        try {
            Files.createSymbolicLink(dir.resolve("repo/dirlink"), dir.resolve("outside"));
        } catch (UnsupportedOperationException | IOException e) {
            assumeTrue(!instruction.contains("dirlink"), "symlinks are not available");
        }

        assertThatThrownBy(() -> Image.fromDockerfile(path.toString(), true))
                .isInstanceOf(IllegalArgumentException.class)
                .hasMessageContaining("forbidden path outside the build context");
    }

    @ParameterizedTest
    @ValueSource(booleans = {false, true})
    void fromDockerfileRejectsADockerfileLinkedOutsideItsDirectoryWhenStrict(boolean absoluteTarget)
            throws IOException {
        write(dir.resolve("outside.txt"), "FROM alpine\n");
        Files.createDirectories(dir.resolve("repo"));
        Path link = dir.resolve("repo/Dockerfile");
        Path target = absoluteTarget ? dir.resolve("outside.txt") : Path.of("..", "outside.txt");
        try {
            Files.createSymbolicLink(link, target);
        } catch (UnsupportedOperationException | IOException e) {
            assumeTrue(false, "symlinks are not available");
        }

        assertThatThrownBy(() -> Image.fromDockerfile(link.toString(), true))
                .isInstanceOf(IllegalArgumentException.class)
                .hasMessageContaining("forbidden path outside the build context");
        assertThat(Image.fromDockerfile(link.toString()).getDockerfile()).isEqualTo("FROM alpine\n");
    }

    @Test
    void fromDockerfileAllowsADockerfileLinkedInsideItsDirectoryWhenStrict() throws IOException {
        write(dir.resolve("repo/build.Dockerfile"), "FROM debian\n");
        try {
            Files.createSymbolicLink(dir.resolve("repo/Dockerfile"), Path.of("build.Dockerfile"));
            Files.createSymbolicLink(dir.resolve("repo-link"), dir.resolve("repo"));
        } catch (UnsupportedOperationException | IOException e) {
            assumeTrue(false, "symlinks are not available");
        }

        for (Path path : new Path[] {dir.resolve("repo/Dockerfile"), dir.resolve("repo-link/Dockerfile")}) {
            assertThat(Image.fromDockerfile(path.toString(), true).getDockerfile()).isEqualTo("FROM debian\n");
        }
    }

    @Test
    void fromDockerfileAllowsASourceInsideTheContextWhenStrict() throws IOException {
        write(dir.resolve("a.txt"), "a");
        Path path = dockerfile(dir.resolve("Dockerfile"), "FROM python:3.12\nCOPY a.txt /app/\n");

        assertThat(archivePaths(Image.fromDockerfile(path.toString(), true))).containsExactly("a.txt");
    }

    @Test
    void fromDockerfileRejectsAMissingDockerfileOrADirectory() {
        assertThatThrownBy(() -> Image.fromDockerfile(dir.resolve("Dockerfile").toString()))
                .isInstanceOf(DaytonaNotFoundException.class)
                .hasMessageContaining("does not exist");
        assertThatThrownBy(() -> Image.fromDockerfile(dir.toString()))
                .isInstanceOf(IllegalArgumentException.class)
                .hasMessageContaining("is not a file");
    }

    @Test
    void uploadLeavesExcludedEntriesOut() throws IOException {
        AtomicReference<byte[]> uploaded = captureUploads();
        Path context = makeContext();
        write(context.resolve(".dockerignore"), ".venv/\n*.log\n");

        upload(new ObjectStorage(s3, "bucket"), context, "env", context.resolve(".dockerignore"));

        assertThat(tarNames(uploaded.get())).containsExactly("env", "env/.dockerignore", "env/src", "env/src/app.py");
    }

    @Test
    void uploadKeepsTheArchiveAndHashWithoutRules() throws IOException {
        AtomicReference<byte[]> uploaded = captureUploads();
        Path context = makeContext();
        Files.createDirectories(context.resolve("empty"));
        write(context.resolve(".dockerignore"), "# only a comment\n\n");
        ObjectStorage storage = new ObjectStorage(s3, "bucket");

        String legacyHash = storage.upload(context, "org", "env");
        byte[] legacyArchive = uploaded.get();
        for (Path dockerignore : new Path[] {null, context.resolve(".dockerignore"), context.resolve("missing")}) {
            assertThat(upload(storage, context, "env", dockerignore)).isEqualTo(legacyHash);
            assertThat(uploaded.get()).isEqualTo(legacyArchive);
        }
    }

    @ParameterizedTest
    @ValueSource(strings = {"env", "x/y"})
    void filteredArchiveMatchesTheUnfilteredOneWhenNothingIsExcluded(String base) throws IOException {
        AtomicReference<byte[]> uploaded = captureUploads();
        Path context = makeContext();
        write(context.resolve(".dockerignore"), "nothing-matches-this\n");
        ObjectStorage storage = new ObjectStorage(s3, "bucket");

        String unfilteredHash = storage.upload(context, "org", base);
        byte[] unfiltered = uploaded.get();
        String filteredHash = upload(storage, context, base, context.resolve(".dockerignore"));

        assertThat(tarNames(uploaded.get())).isEqualTo(tarNames(unfiltered));
        assertThat(uploaded.get()).isEqualTo(unfiltered);
        assertThat(filteredHash).isEqualTo(unfilteredHash);
    }

    @Test
    void ignoredFilesDoNotChangeTheContextHash() throws IOException {
        Path context = makeContext();
        write(context.resolve(".dockerignore"), ".venv\n*.log\n");
        org.mockito.Mockito.when(s3.headObject(any(HeadObjectRequest.class))).thenReturn(HeadObjectResponse.builder().build());
        ObjectStorage storage = new ObjectStorage(s3, "bucket");

        String first = upload(storage, context, "env", context.resolve(".dockerignore"));
        assertThat(first).isNotEqualTo(storage.upload(context, "org", "env"));
        write(context.resolve(".venv/bin/python3"), "another interpreter");
        write(context.resolve("more.log"), "noise");
        assertThat(upload(storage, context, "env", context.resolve(".dockerignore"))).isEqualTo(first);
        write(context.resolve("src/app.py"), "print(2)");
        assertThat(upload(storage, context, "env", context.resolve(".dockerignore"))).isNotEqualTo(first);
    }

    @Test
    void contextHashIsTheHashOfTheArchivedBytes() throws Exception {
        AtomicReference<byte[]> uploaded = captureUploads();
        Path context = makeContext();
        write(context.resolve(".dockerignore"), "*.log\n");

        String hash = upload(new ObjectStorage(s3, "bucket"), context, "env", context.resolve(".dockerignore"));

        StringBuilder expected = new StringBuilder();
        for (byte b : MessageDigest.getInstance("MD5").digest(uploaded.get())) {
            expected.append(String.format("%02x", b));
        }
        assertThat(hash).isEqualTo(expected.toString());
    }

    @Test
    void uploadsAnEmptyArchiveForASourceTheRulesExcludeEntirely() throws IOException {
        AtomicReference<byte[]> uploaded = captureUploads();
        Path context = makeContext();
        write(context.resolve(".dockerignore"), ".venv\n*.log\n");
        ObjectStorage storage = new ObjectStorage(s3, "bucket");

        upload(storage, context.resolve(".venv"), ".venv", context.resolve(".dockerignore"));
        assertThat(tarNames(uploaded.get())).isEmpty();
        upload(storage, context.resolve("debug.log"), "debug.log", context.resolve(".dockerignore"));
        assertThat(tarNames(uploaded.get())).isEmpty();
    }

    @Test
    void uploadFailsOnAPatternDockerRejectsWithoutUploading() throws IOException {
        Path context = makeContext();
        write(context.resolve(".dockerignore"), "*.log\n[\n");

        assertThatThrownBy(() -> upload(new ObjectStorage(s3, "bucket"), context, "env", context.resolve(".dockerignore")))
                .hasMessageContaining(".dockerignore:2: invalid pattern");
        verify(s3, never()).putObject(any(PutObjectRequest.class), any(RequestBody.class));
    }

    @Test
    void filteredArchiveStoresSymlinksAsLinks() throws IOException {
        AtomicReference<byte[]> uploaded = captureUploads();
        Path context = dir.resolve("env");
        write(context.resolve("target.txt"), "target");
        try {
            Files.createSymbolicLink(context.resolve("link.txt"), Path.of("target.txt"));
        } catch (UnsupportedOperationException | IOException e) {
            assumeTrue(false, "symlinks are not available");
        }
        write(context.resolve(".dockerignore"), "*.log\n");

        upload(new ObjectStorage(s3, "bucket"), context, "env", context.resolve(".dockerignore"));

        TarArchiveEntry link = tarEntries(uploaded.get()).get("env/link.txt");
        assertThat(link.isSymbolicLink()).isTrue();
        assertThat(link.getLinkName()).isEqualTo("target.txt");
    }

    @Test
    void uploadsEveryMatchOfACopyGlobWhenTheRulesExcludeSomeOfThem() throws IOException {
        AtomicReference<byte[]> uploaded = captureUploads();
        write(dir.resolve("app.py"), "print(1)");
        write(dir.resolve("test_app.py"), "assert True");
        write(dir.resolve(".dockerignore"), "test_*.py\n");
        Path path = dockerfile(dir.resolve("Dockerfile"), "FROM python:3.12\nCOPY *.py /app/\n");
        Image image = Image.fromDockerfile(path.toString());
        assertThat(archivePaths(image)).containsExactly("app.py", "test_app.py");
        ObjectStorage storage = new ObjectStorage(s3, "bucket");

        Map<String, List<String>> archives = new LinkedHashMap<>();
        for (Image.Context context : image.getContexts()) {
            upload(storage, Path.of(context.getSourcePath()), context.getArchivePath(), Path.of(context.getDockerignorePath()));
            archives.put(context.getArchivePath(), tarNames(uploaded.get()));
        }

        assertThat(archives).containsExactly(Map.entry("app.py", List.of("app.py")), Map.entry("test_app.py", List.of()));
    }

    private static boolean mkfifo(Path path) {
        try {
            return new ProcessBuilder("mkfifo", path.toString()).start().waitFor() == 0;
        } catch (IOException e) {
            return false;
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            return false;
        }
    }

    @Test
    void uploadLeavesSpecialFilesOutWithoutBlocking() throws IOException {
        Path context = dir.resolve("env");
        write(context.resolve("app.py"), "print(1)");
        write(context.resolve(".dockerignore"), "*.log\n");
        assumeTrue(mkfifo(context.resolve("fifo")), "requires mkfifo");
        AtomicReference<byte[]> uploaded = captureUploads();
        ObjectStorage storage = new ObjectStorage(s3, "bucket");

        for (Path dockerignore : new Path[] {null, context.resolve(".dockerignore")}) {
            assertTimeoutPreemptively(Duration.ofSeconds(10), () -> upload(storage, context, "env", dockerignore));
            assertThat(tarNames(uploaded.get())).as(String.valueOf(dockerignore))
                    .containsExactly("env", "env/.dockerignore", "env/app.py");
        }
    }

    @Test
    void uploadRejectsASpecialFileSource() {
        assumeTrue(mkfifo(dir.resolve("fifo")), "requires mkfifo");

        assertTimeoutPreemptively(Duration.ofSeconds(10), () ->
                assertThatThrownBy(() -> new ObjectStorage(s3, "bucket").upload(dir.resolve("fifo"), "org", "fifo"))
                        .hasMessageContaining("not a regular file, directory or symlink"));
    }

    @Test
    void uploadArchivesNestedSourcesAtTheirDockerfilePath() throws IOException {
        AtomicReference<byte[]> uploaded = captureUploads();
        write(dir.resolve("src/app.py"), "print(1)");
        write(dir.resolve("src/lib/util.py"), "print(2)");
        write(dir.resolve("src/debug.log"), "log");
        write(dir.resolve(".dockerignore"), "src/*.log\n");
        Path path = dockerfile(dir.resolve("Dockerfile"), "FROM python:3.12\nCOPY src/app.py /app/\nCOPY src/lib /app/lib\n");
        ObjectStorage storage = new ObjectStorage(s3, "bucket");

        List<List<String>> archives = new ArrayList<>();
        for (Image.Context context : Image.fromDockerfile(path.toString()).getContexts()) {
            upload(storage, Path.of(context.getSourcePath()), context.getArchivePath(), Path.of(context.getDockerignorePath()));
            archives.add(tarNames(uploaded.get()));
        }

        assertThat(archives).containsExactly(List.of("src/app.py"), List.of("src/lib", "src/lib/util.py"));
    }

    @Test
    void fromDockerfileStartsLaterInstructionsOnANewLine() throws IOException {
        Path path = dockerfile(dir.resolve("Dockerfile"), "FROM python:3.12");

        Image image = Image.fromDockerfile(path.toString()).runCommands("echo hi");

        assertThat(image.getDockerfile()).isEqualTo("FROM python:3.12\nRUN echo hi\n");
    }

    @Test
    void fromDockerfileMatchesTheContextDirectoryLiterally() throws IOException {
        assumeTrue(java.io.File.separatorChar == '/', "Windows paths cannot hold glob characters");
        // "ctx[1]" read as a pattern matches "ctx1", a different directory.
        write(dir.resolve("ctx1/a.txt"), "wrong");
        write(dir.resolve("ctx[1]/a.txt"), "right");
        write(dir.resolve("ctx[1]/b.txt"), "right");
        Path path = dockerfile(dir.resolve("ctx[1]/Dockerfile"), "FROM alpine\nCOPY a.txt *.txt /app/\n");

        List<String> sources = new ArrayList<>();
        for (Image.Context context : Image.fromDockerfile(path.toString()).getContexts()) {
            sources.add(context.getSourcePath());
        }

        Path context = dir.resolve("ctx[1]").toAbsolutePath();
        assertThat(sources).containsExactly(
                context.resolve("a.txt").toString(), context.resolve("a.txt").toString(), context.resolve("b.txt").toString());
    }
}
