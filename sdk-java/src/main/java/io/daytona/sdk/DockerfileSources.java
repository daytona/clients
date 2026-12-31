// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;

import java.io.File;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.util.ArrayList;
import java.util.List;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/** Finds the build context sources of the {@code COPY} instructions in a Dockerfile. */
final class DockerfileSources {
    /** A local file or directory a {@code COPY} instruction reads from the build context. */
    static final class Source {
        final Path localPath;
        final String archivePath;

        Source(Path localPath, String archivePath) {
            this.localPath = localPath;
            this.archivePath = archivePath;
        }
    }

    private static final Pattern COPY = Pattern.compile("^\\s*COPY\\s+", Pattern.CASE_INSENSITIVE);
    private static final Pattern FROM_STAGE = Pattern.compile("--from=", Pattern.CASE_INSENSITIVE);
    private static final Pattern WINDOWS_DRIVE = Pattern.compile("^[A-Za-z]:");
    private static final ObjectMapper JSON = new ObjectMapper();

    private DockerfileSources() {}

    /**
     * Lists the sources of the {@code COPY} instructions in {@code dockerfile}.
     *
     * @param contextDir absolute build context directory that relative sources are resolved against
     * @param realRoot resolved context directory to confine sources to, or {@code null}
     * @throws IllegalArgumentException if {@code realRoot} is set and a source lies outside it
     */
    static List<Source> extract(String dockerfile, Path contextDir, Path realRoot) {
        List<Source> sources = new ArrayList<>();
        for (String line : logicalLines(dockerfile)) {
            String trimmed = line.trim();
            if (trimmed.isEmpty() || trimmed.startsWith("#")) {
                continue;
            }
            Matcher copy = COPY.matcher(line);
            if (!copy.lookingAt() || FROM_STAGE.matcher(line.substring(copy.end())).find()) {
                continue;
            }
            // Heredoc COPY instructions carry inline content, not file references.
            if (line.contains("<<")) {
                continue;
            }
            List<String> copySources = parseSources(line);
            if (copySources == null) {
                continue;
            }
            for (String source : copySources) {
                if (realRoot != null) {
                    ensureSourceWithinContext(source);
                }
                boolean absolute = source.startsWith("/") || source.startsWith(File.separator)
                        || (File.separatorChar == '\\' && WINDOWS_DRIVE.matcher(source).find());
                String pattern = absolute ? source : join(contextDir, source);
                // Only the source is a pattern; the context directory is matched literally.
                String globPattern = absolute ? source : join(Paths.get(GoGlob.escape(contextDir.toString())), source);
                List<String> matches;
                try {
                    matches = GoGlob.glob(globPattern);
                } catch (GoGlob.BadPatternException | IOException e) {
                    matches = List.of();
                }
                if (matches.isEmpty()) {
                    // A source that matches nothing is kept, so that the upload reports it missing.
                    matches = List.of(pattern);
                }
                for (String match : matches) {
                    Path local = Paths.get(match);
                    ensureWithinBuildContext(realRoot, local);
                    sources.add(new Source(local, archivePath(local, contextDir, absolute)));
                }
            }
        }
        return sources;
    }

    /** Go's filepath.Join: the joined path, lexically cleaned. */
    private static String join(Path dir, String source) {
        if (File.separatorChar == '/') {
            return DockerIgnore.clean(dir + "/" + source);
        }
        return dir.resolve(source).normalize().toString();
    }

    /**
     * Where Docker looks for a {@code COPY} source in the build context: a relative source below the
     * context root, and an absolute one at its path without the root.
     */
    private static String archivePath(Path local, Path contextDir, boolean absolute) {
        if (absolute) {
            Path root = local.getRoot();
            String path = (root == null ? local : root.relativize(local)).toString();
            return path.replace(File.separatorChar, '/');
        }
        String relative = contextDir.relativize(local.normalize()).toString().replace(File.separatorChar, '/');
        return relative.isEmpty() ? "." : relative;
    }

    /**
     * Rejects a source that names something outside the build context. This is decided on the
     * source itself, before anything is read, so that a source is accepted or rejected the same way
     * whether or not it exists on disk.
     */
    private static void ensureSourceWithinContext(String source) {
        // A backslash is a separator on Windows, so fold it before deciding: otherwise
        // "..\secret.txt" reads as an ordinary filename here and as a traversal there.
        String candidate = source.replace('\\', '/');
        String normalized = DockerIgnore.clean(candidate);
        if (candidate.startsWith("/") || WINDOWS_DRIVE.matcher(source).find() || normalized.equals("..")
                || normalized.startsWith("../")) {
            throw new IllegalArgumentException("forbidden path outside the build context: " + source);
        }
    }

    /**
     * Rejects a source that resolves outside the build context, for example through a symlinked
     * parent directory. {@code realRoot} is {@code null} unless the caller asked for a strict build
     * context.
     */
    static void ensureWithinBuildContext(Path realRoot, Path candidate) {
        if (realRoot == null || !Files.exists(candidate, LinkOption.NOFOLLOW_LINKS)) {
            return;
        }
        Path resolved;
        try {
            resolved = candidate.toRealPath();
        } catch (IOException e) {
            // A symlink whose target is missing still leaves the context.
            throw new IllegalArgumentException("forbidden path outside the build context: " + candidate, e);
        }
        // A case-insensitive file system may spell the context in another case in the two paths.
        if (!resolved.startsWith(realRoot) && DockerIgnore.relativeBySameFile(resolved, realRoot) == null) {
            throw new IllegalArgumentException("forbidden path outside the build context: " + resolved);
        }
    }

    /** Joins backslash-continued physical lines into logical instruction lines. */
    static List<String> logicalLines(String dockerfile) {
        List<String> lines = new ArrayList<>();
        StringBuilder current = null;
        for (String physical : dockerfile.split("\n", -1)) {
            if (physical.endsWith("\r")) {
                physical = physical.substring(0, physical.length() - 1);
            }
            boolean isComment = physical.stripLeading().startsWith("#");
            if (current != null && (physical.isBlank() || isComment)) {
                // Docker drops empty and comment lines inside a continued instruction.
                continue;
            }
            String stripped = physical.stripTrailing();
            // A trailing backslash on a comment line is literal; comments never continue.
            boolean continued = !isComment && stripped.endsWith("\\");
            String segment = continued ? stripped.substring(0, stripped.length() - 1) : physical;
            current = current == null ? new StringBuilder(segment) : current.append(segment);
            if (!continued) {
                lines.add(current.toString());
                current = null;
            }
        }
        if (current != null) {
            lines.add(current.toString());
        }
        return lines;
    }

    /** The sources of a {@code COPY} instruction, or {@code null} when it cannot be parsed. */
    static List<String> parseSources(String line) {
        String parts = line.trim().substring(4).trim();
        // Skip leading flags. Value-taking flags use the --flag=value form and boolean flags stand
        // alone, so a flag never consumes the token that follows it.
        while (parts.startsWith("--")) {
            String[] flagAndRest = parts.split("\\s+", 2);
            parts = flagAndRest.length > 1 ? flagAndRest[1] : "";
        }
        List<String> elements;
        if (parts.startsWith("[")) {
            elements = parseJsonArray(parts);
        } else {
            elements = splitShellWords(parts);
        }
        if (elements == null || elements.size() < 2) {
            return null;
        }
        return elements.subList(0, elements.size() - 1);
    }

    private static List<String> parseJsonArray(String text) {
        JsonNode node;
        try {
            node = JSON.readTree(text);
        } catch (JsonProcessingException e) {
            return null;
        }
        if (node == null || !node.isArray()) {
            return null;
        }
        List<String> elements = new ArrayList<>();
        for (JsonNode element : node) {
            if (!element.isTextual()) {
                return null;
            }
            elements.add(element.asText());
        }
        return elements;
    }

    /**
     * Splits text into words the way POSIX shells quote them: single quotes are literal, a backslash
     * escapes the next character, and inside double quotes it escapes only a double quote or a
     * backslash. Returns {@code null} for unbalanced quoting.
     */
    static List<String> splitShellWords(String text) {
        List<String> words = new ArrayList<>();
        StringBuilder word = new StringBuilder();
        boolean inWord = false;
        int i = 0;
        while (i < text.length()) {
            char c = text.charAt(i);
            if (c == ' ' || c == '\t' || c == '\n' || c == '\r') {
                if (inWord) {
                    words.add(word.toString());
                    word.setLength(0);
                    inWord = false;
                }
                i++;
            } else if (c == '\\') {
                if (i + 1 >= text.length()) {
                    return null;
                }
                word.append(text.charAt(i + 1));
                inWord = true;
                i += 2;
            } else if (c == '\'') {
                int end = text.indexOf('\'', i + 1);
                if (end < 0) {
                    return null;
                }
                word.append(text, i + 1, end);
                inWord = true;
                i = end + 1;
            } else if (c == '"') {
                i++;
                while (i < text.length() && text.charAt(i) != '"') {
                    if (text.charAt(i) == '\\' && i + 1 < text.length()
                            && (text.charAt(i + 1) == '"' || text.charAt(i + 1) == '\\')) {
                        i++;
                    }
                    word.append(text.charAt(i));
                    i++;
                }
                if (i >= text.length()) {
                    return null;
                }
                inWord = true;
                i++;
            } else {
                word.append(c);
                inWord = true;
                i++;
            }
        }
        if (inWord) {
            words.add(word.toString());
        }
        return words;
    }
}
