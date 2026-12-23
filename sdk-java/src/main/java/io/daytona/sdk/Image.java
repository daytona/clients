// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaException;
import io.daytona.sdk.exception.DaytonaNotFoundException;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.StringJoiner;

/**
 * Declarative image builder used to define Sandbox runtime environments.
 *
 * <p>Use factory methods such as {@link #base(String)} or {@link #debianSlim(String)} and chain
 * mutating methods to append Dockerfile instructions.
 *
 * <p>Local files and directories added with {@link #addLocalFile(String, String)} and
 * {@link #addLocalDir(String, String)} are uploaded to Daytona object storage as build contexts
 * when the image is used to create a snapshot or a Sandbox.
 */
public class Image {
    /**
     * A local file or directory that is part of the image build context.
     *
     * <p>The source path is uploaded to object storage and made available inside the build context
     * under {@link #getArchivePath()}, which is the path referenced by the generated {@code COPY}
     * instruction.
     */
    public static final class Context {
        private final String sourcePath;
        private final String archivePath;
        private final String dockerignorePath;

        Context(String sourcePath, String archivePath) {
            this(sourcePath, archivePath, null);
        }

        Context(String sourcePath, String archivePath, String dockerignorePath) {
            this.sourcePath = sourcePath;
            this.archivePath = archivePath;
            this.dockerignorePath = dockerignorePath;
        }

        /**
         * Returns the local filesystem path of the file or directory.
         *
         * @return absolute local path
         */
        public String getSourcePath() {
            return sourcePath;
        }

        /**
         * Returns the path of the entry within the uploaded build context archive.
         *
         * @return archive-relative path
         */
        public String getArchivePath() {
            return archivePath;
        }

        /**
         * Returns the {@code .dockerignore} of the build context the source belongs to. Entries it
         * excludes are not uploaded.
         *
         * @return path of the {@code .dockerignore}, or {@code null} for contexts added with
         *     {@link Image#addLocalFile(String, String)} or {@link Image#addLocalDir(String, String)},
         *     which upload everything
         */
        public String getDockerignorePath() {
            return dockerignorePath;
        }

        @Override
        public boolean equals(Object o) {
            if (this == o) return true;
            if (!(o instanceof Context)) return false;
            Context other = (Context) o;
            return sourcePath.equals(other.sourcePath) && archivePath.equals(other.archivePath)
                    && Objects.equals(dockerignorePath, other.dockerignorePath);
        }

        @Override
        public int hashCode() {
            return dockerignorePath == null
                    ? Objects.hash(sourcePath, archivePath)
                    : Objects.hash(sourcePath, archivePath, dockerignorePath);
        }

        @Override
        public String toString() {
            String dockerignore = dockerignorePath == null ? "" : ", dockerignorePath='" + dockerignorePath + "'";
            return "Context{sourcePath='" + sourcePath + "', archivePath='" + archivePath + "'" + dockerignore + "}";
        }
    }

    private final StringBuilder dockerfile = new StringBuilder();
    private final List<Context> contexts = new ArrayList<>();

    private Image() {}

    /**
     * Creates an image definition from an existing base image.
     *
     * @param baseImage base image reference (for example {@code python:3.12-slim-bookworm})
     * @return new {@link Image} initialized with a {@code FROM} instruction
     */
    public static Image base(String baseImage) {
        Image image = new Image();
        image.dockerfile.append("FROM ").append(baseImage).append("\n");
        return image;
    }

    /**
     * Creates a Python Debian slim image.
     *
     * @param pythonVersion Python version to use; defaults to {@code 3.11} when {@code null} or empty
     * @return new {@link Image} using a Python slim base image
     */
    public static Image debianSlim(String pythonVersion) {
        String version = pythonVersion == null || pythonVersion.isEmpty() ? "3.11" : pythonVersion;
        return base("python:" + version + "-slim");
    }

    /**
     * Creates an image definition from an existing Dockerfile.
     *
     * <p>The Dockerfile's directory is the build context: the sources of its {@code COPY}
     * instructions are uploaded to Daytona object storage when the image is used to create a
     * snapshot or a Sandbox. Like Docker, files excluded by {@code <Dockerfile name>.dockerignore}
     * next to the Dockerfile, or else by {@code .dockerignore} in the context, are not uploaded. A
     * {@code COPY} source reached through a linked directory is matched by the path it resolves to in
     * the context as well. When the rules exclude it, it is left out without an error, just as
     * excluded entries of a directory are left out.
     *
     * <p>A {@code COPY} source outside the Dockerfile's directory, such as {@code ../shared} or an
     * absolute path, is read and uploaded as well. Use {@link #fromDockerfile(String, boolean)} with
     * {@code strictContext} to reject such sources instead.
     *
     * <pre>{@code
     * Image image = Image.fromDockerfile("Dockerfile");
     * }</pre>
     *
     * @param path path to the Dockerfile; a leading {@code ~} is expanded to the user home
     * @return new {@link Image} holding the Dockerfile and its build context sources
     * @throws DaytonaNotFoundException if the Dockerfile does not exist
     * @throws IllegalArgumentException if {@code path} exists but is not a regular file
     */
    public static Image fromDockerfile(String path) {
        return fromDockerfile(path, false);
    }

    /**
     * Creates an image definition from an existing Dockerfile.
     *
     * <p>Like {@link #fromDockerfile(String)}. With {@code strictContext}, a {@code COPY} source that
     * resolves outside the Dockerfile's directory is rejected instead of read. Sources that
     * legitimately live elsewhere belong in {@link #addLocalFile(String, String)} or
     * {@link #addLocalDir(String, String)}. The Dockerfile itself is covered too: a Dockerfile that
     * resolves outside its own directory, for example a symbolic link to a file elsewhere, is
     * rejected before it is read.
     *
     * @param path path to the Dockerfile; a leading {@code ~} is expanded to the user home
     * @param strictContext whether to reject the Dockerfile and {@code COPY} sources that resolve
     *     outside the build context
     * @return new {@link Image} holding the Dockerfile and its build context sources
     * @throws DaytonaNotFoundException if the Dockerfile does not exist
     * @throws IllegalArgumentException if {@code path} exists but is not a regular file, or
     *     {@code strictContext} is set and the Dockerfile or a source lies outside the build
     *     context
     */
    public static Image fromDockerfile(String path, boolean strictContext) {
        Path dockerfilePath = expandUserHome(path).toAbsolutePath().normalize();
        if (!Files.exists(dockerfilePath)) {
            throw new DaytonaNotFoundException("Dockerfile " + path + " does not exist");
        }
        if (!Files.isRegularFile(dockerfilePath)) {
            throw new IllegalArgumentException("Dockerfile path " + path + " exists but is not a file");
        }
        Path contextDir = dockerfilePath.getParent();
        Path realRoot = null;
        if (strictContext) {
            try {
                realRoot = contextDir.toRealPath();
            } catch (IOException e) {
                throw new DaytonaException("Failed to resolve build context " + contextDir + ": " + e.getMessage(), e);
            }
            DockerfileSources.ensureWithinBuildContext(realRoot, dockerfilePath);
        }
        String content;
        try {
            content = new String(Files.readAllBytes(dockerfilePath), StandardCharsets.UTF_8);
        } catch (IOException e) {
            throw new DaytonaException("Failed to read Dockerfile " + path + ": " + e.getMessage(), e);
        }
        // Like Docker, a Dockerfile-specific ignore file takes precedence over the context's one.
        Path dockerignore = dockerfilePath.resolveSibling(dockerfilePath.getFileName() + ".dockerignore");
        if (!Files.isRegularFile(dockerignore)) {
            dockerignore = contextDir.resolve(".dockerignore");
        }

        Image image = new Image();
        image.dockerfile.append(content);
        if (!content.isEmpty() && !content.endsWith("\n")) {
            // Instructions added later start on a line of their own.
            image.dockerfile.append('\n');
        }
        for (DockerfileSources.Source source : DockerfileSources.extract(content, contextDir, realRoot)) {
            image.contexts.add(new Context(source.localPath.toString(), source.archivePath, dockerignore.toString()));
        }
        return image;
    }

    /**
     * Adds a {@code pip install} instruction for one or more packages.
     *
     * @param packages package names to install
     * @return this {@link Image} for method chaining
     */
    public Image pipInstall(String... packages) {
        if (packages == null || packages.length == 0) {
            return this;
        }
        StringJoiner joiner = new StringJoiner(" ");
        for (String pkg : packages) {
            joiner.add(pkg);
        }
        dockerfile.append("RUN pip install ").append(joiner.toString()).append("\n");
        return this;
    }

    /**
     * Adds one or more {@code RUN} instructions.
     *
     * @param commands shell commands to execute during image build
     * @return this {@link Image} for method chaining
     */
    public Image runCommands(String... commands) {
        if (commands == null || commands.length == 0) {
            return this;
        }
        for (String cmd : commands) {
            dockerfile.append("RUN ").append(cmd).append("\n");
        }
        return this;
    }

    /**
     * Adds environment variables using {@code ENV} instructions.
     *
     * @param envVars environment variables to set in the image
     * @return this {@link Image} for method chaining
     */
    public Image env(Map<String, String> envVars) {
        if (envVars == null) {
            return this;
        }
        for (Map.Entry<String, String> e : envVars.entrySet()) {
            dockerfile.append("ENV ").append(e.getKey()).append("=\"").append(e.getValue().replace("\"", "\\\"")).append("\"\n");
        }
        return this;
    }

    /**
     * Sets the default working directory using a {@code WORKDIR} instruction.
     *
     * @param path working directory path
     * @return this {@link Image} for method chaining
     */
    public Image workdir(String path) {
        dockerfile.append("WORKDIR ").append(path).append("\n");
        return this;
    }

    /**
     * Sets the container entrypoint.
     *
     * @param commands entrypoint command and arguments
     * @return this {@link Image} for method chaining
     */
    public Image entrypoint(String... commands) {
        dockerfile.append("ENTRYPOINT ").append(jsonArray(commands)).append("\n");
        return this;
    }

    /**
     * Sets the default container command.
     *
     * @param commands default command and arguments
     * @return this {@link Image} for method chaining
     */
    public Image cmd(String... commands) {
        dockerfile.append("CMD ").append(jsonArray(commands)).append("\n");
        return this;
    }

    /**
     * Adds a local file to the image.
     *
     * <p>The file is uploaded to Daytona object storage as part of the build context when the image
     * is used to create a snapshot or a Sandbox, and copied to {@code remotePath} with a
     * {@code COPY} instruction. If {@code remotePath} ends with {@code /}, the local file name is
     * appended to it. Symlinks in {@code localPath} are resolved before the file is recorded.
     *
     * <pre>{@code
     * Image image = Image.debianSlim("3.12")
     *     .addLocalFile("requirements.txt", "/home/daytona/requirements.txt");
     * }</pre>
     *
     * @param localPath path to the local file; a leading {@code ~} is expanded to the user home
     * @param remotePath destination path inside the image
     * @return this {@link Image} for method chaining
     * @throws DaytonaNotFoundException if {@code localPath} does not exist
     * @throws IllegalArgumentException if {@code localPath} exists but is not a regular file
     */
    public Image addLocalFile(String localPath, String remotePath) {
        Path expanded = expandUserHome(localPath);
        if (!Files.exists(expanded)) {
            throw new DaytonaNotFoundException("Local file " + localPath + " does not exist");
        }
        if (!Files.isRegularFile(expanded)) {
            throw new IllegalArgumentException("Local path " + localPath + " exists but is not a file");
        }
        String destination = remotePath;
        if (destination.endsWith("/")) {
            destination = destination + expanded.getFileName();
        }
        return addContext(expanded, destination);
    }

    /**
     * Adds a local directory to the image.
     *
     * <p>The directory is uploaded to Daytona object storage as part of the build context when the
     * image is used to create a snapshot or a Sandbox, and copied to {@code remotePath} with a
     * {@code COPY} instruction. Symlinks in {@code localPath} itself are resolved; symlinks inside
     * the directory are preserved as symlinks in the build context.
     *
     * <pre>{@code
     * Image image = Image.debianSlim("3.12").addLocalDir("src", "/home/daytona/src");
     * }</pre>
     *
     * @param localPath path to the local directory; a leading {@code ~} is expanded to the user home
     * @param remotePath destination path inside the image
     * @return this {@link Image} for method chaining
     * @throws DaytonaNotFoundException if {@code localPath} does not exist
     * @throws IllegalArgumentException if {@code localPath} exists but is not a directory, or is a
     *     filesystem root
     */
    public Image addLocalDir(String localPath, String remotePath) {
        Path expanded = expandUserHome(localPath);
        if (!Files.exists(expanded)) {
            throw new DaytonaNotFoundException("Local directory " + localPath + " does not exist");
        }
        if (!Files.isDirectory(expanded)) {
            throw new IllegalArgumentException("Local path " + localPath + " exists but is not a directory");
        }
        return addContext(expanded, remotePath);
    }

    private Image addContext(Path source, String remotePath) {
        Path resolved;
        try {
            resolved = source.toRealPath();
        } catch (IOException e) {
            throw new DaytonaNotFoundException("Local path " + source + " could not be resolved: " + e.getMessage(), e);
        }
        String archivePath = ObjectStorage.computeArchiveBasePath(resolved);
        contexts.add(new Context(resolved.toString(), archivePath));
        dockerfile.append("COPY ").append(jsonArray(archivePath, remotePath)).append("\n");
        return this;
    }

    private static Path expandUserHome(String path) {
        Objects.requireNonNull(path, "localPath");
        if (path.equals("~") || path.startsWith("~/") || path.startsWith("~\\")) {
            return Paths.get(System.getProperty("user.home"), path.substring(1));
        }
        return Paths.get(path);
    }

    /**
     * Returns generated Dockerfile content.
     *
     * @return Dockerfile text assembled by this builder
     */
    public String getDockerfile() {
        return dockerfile.toString();
    }

    /**
     * Returns the local build contexts registered with {@link #fromDockerfile(String)},
     * {@link #addLocalFile(String, String)} and {@link #addLocalDir(String, String)}, in insertion
     * order.
     *
     * @return unmodifiable list of build contexts
     */
    public List<Context> getContexts() {
        return Collections.unmodifiableList(contexts);
    }

    private String jsonArray(String... values) {
        StringJoiner joiner = new StringJoiner(",", "[", "]");
        if (values != null) {
            for (String v : values) {
                joiner.add(jsonString(v));
            }
        }
        return joiner.toString();
    }

    private static String jsonString(String value) {
        StringBuilder sb = new StringBuilder(value.length() + 2).append('"');
        for (int i = 0; i < value.length(); i++) {
            char c = value.charAt(i);
            switch (c) {
                case '"': sb.append("\\\""); break;
                case '\\': sb.append("\\\\"); break;
                case '\b': sb.append("\\b"); break;
                case '\f': sb.append("\\f"); break;
                case '\n': sb.append("\\n"); break;
                case '\r': sb.append("\\r"); break;
                case '\t': sb.append("\\t"); break;
                default:
                    if (c < 0x20) {
                        sb.append(String.format("\\u%04x", (int) c));
                    } else {
                        sb.append(c);
                    }
            }
        }
        return sb.append('"').toString();
    }
}
