// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaException;

import java.io.File;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.charset.CharacterCodingException;
import java.nio.charset.CodingErrorAction;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.regex.Pattern;
import java.util.stream.Stream;

/**
 * The {@code .dockerignore} rules of one build context.
 *
 * <p>Matching follows Docker's own rules (moby/patternmatcher and the BuildKit context walker), not
 * {@code .gitignore} rules: every pattern is anchored at the context root, {@code *} and {@code ?}
 * never cross a {@code /}, {@code **} spans any number of directories, a later {@code !} rule
 * re-includes what an earlier rule excluded, and a rule that matches a directory excludes everything
 * below it. A pattern Docker rejects fails the upload instead of being skipped.
 */
final class DockerIgnore {
    private enum MatchType { EXACT, PREFIX, SUFFIX, REGEX }

    private static final class Rule {
        final String cleaned;
        final boolean exclusion;
        final MatchType matchType;
        final Pattern regex;

        Rule(String cleaned, boolean exclusion, MatchType matchType, Pattern regex) {
            this.cleaned = cleaned;
            this.exclusion = exclusion;
            this.matchType = matchType;
            this.regex = regex;
        }

        boolean matches(String path) {
            switch (matchType) {
                case EXACT:
                    return path.equals(cleaned);
                case PREFIX:
                    return path.startsWith(cleaned.substring(0, cleaned.length() - 2));
                case SUFFIX:
                    String suffix = cleaned.substring(2);
                    return path.endsWith(suffix) || (suffix.startsWith("/") && path.equals(suffix.substring(1)));
                default:
                    // Like Go's MatchString, the regexp may match anywhere; its own anchors decide.
                    return regex.matcher(path).find();
            }
        }

        String withoutTrailingGlob() {
            String text = cleaned;
            if (text.endsWith("/**")) {
                text = text.substring(0, text.length() - 3);
            }
            if (text.endsWith("/*")) {
                text = text.substring(0, text.length() - 2);
            }
            return text;
        }
    }

    // Regexp metacharacters Docker escapes so that they match literally. Its escape table is meant to
    // cover "{", "|" and "}" too but overflows for them, so those reach the regexp unescaped.
    private static final String LITERAL_REGEX_CHARS = ".+()$";
    // Characters that make a pattern more than a plain path prefix.
    private static final String WILDCARD_CHARS = "*[]?^\\";
    private static final byte[] UTF8_BOM = {(byte) 0xEF, (byte) 0xBB, (byte) 0xBF};

    private final Path contextRoot;
    private final List<Rule> rules;
    private final boolean hasExclusions;
    private final boolean onlyPrefixExclusions;

    private DockerIgnore(Path contextRoot, List<Rule> rules) {
        this.contextRoot = contextRoot;
        this.rules = rules;
        boolean exclusions = false;
        boolean onlyPrefix = true;
        for (Rule rule : rules) {
            if (rule.exclusion) {
                exclusions = true;
                String text = rule.withoutTrailingGlob();
                for (int i = 0; i < text.length(); i++) {
                    if (WILDCARD_CHARS.indexOf(text.charAt(i)) >= 0) {
                        onlyPrefix = false;
                    }
                }
            }
        }
        this.hasExclusions = exclusions;
        this.onlyPrefixExclusions = onlyPrefix;
    }

    /**
     * Reads the rules at {@code dockerignorePath}.
     *
     * @return the rules, or {@code null} when there is no such file or it has no rules, so that
     *     callers keep the unfiltered behaviour for contexts without a {@code .dockerignore}
     * @throws DaytonaException if the file holds a pattern Docker rejects
     */
    static DockerIgnore load(Path dockerignorePath) {
        if (dockerignorePath == null || !Files.isRegularFile(dockerignorePath)) {
            return null;
        }
        byte[] content;
        try {
            content = Files.readAllBytes(dockerignorePath);
        } catch (IOException e) {
            throw new DaytonaException("Failed to read " + dockerignorePath + ": " + e.getMessage(), e);
        }
        List<Rule> rules = parse(content, dockerignorePath.toString(), File.separatorChar == '\\');
        if (rules.isEmpty()) {
            return null;
        }
        return new DockerIgnore(dockerignorePath.toAbsolutePath().normalize().getParent(), rules);
    }

    /** Parses {@code .dockerignore} content, in file order, the way Docker reads it. */
    static List<Rule> parse(byte[] content, String source, boolean windows) {
        List<Rule> rules = new ArrayList<>();
        int lineNumber = 0;
        int start = 0;
        while (start <= content.length) {
            int end = start;
            while (end < content.length && content[end] != '\n') {
                end++;
            }
            byte[] raw = Arrays.copyOfRange(content, start, end);
            start = end + 1;
            lineNumber++;
            if (raw.length > 0 && raw[raw.length - 1] == '\r') {
                raw = Arrays.copyOf(raw, raw.length - 1);
            }
            if (lineNumber == 1 && raw.length >= 3 && Arrays.equals(Arrays.copyOf(raw, 3), UTF8_BOM)) {
                raw = Arrays.copyOfRange(raw, 3, raw.length);
            }
            if (raw.length > 0 && raw[0] == '#') {
                continue;
            }
            String line;
            try {
                line = StandardCharsets.UTF_8.newDecoder()
                        .onMalformedInput(CodingErrorAction.REPORT)
                        .onUnmappableCharacter(CodingErrorAction.REPORT)
                        .decode(ByteBuffer.wrap(raw))
                        .toString();
            } catch (CharacterCodingException e) {
                throw invalid(source, lineNumber, new String(raw, StandardCharsets.UTF_8), "not valid UTF-8");
            }
            try {
                Rule rule = readLine(line, windows);
                if (rule != null) {
                    rules.add(rule);
                }
            } catch (GoRegexp.InvalidRegexpException | GoGlob.BadPatternException e) {
                throw invalid(source, lineNumber, line, e.getMessage());
            }
        }
        return rules;
    }

    private static DaytonaException invalid(String source, int lineNumber, String line, String reason) {
        return new DaytonaException(source + ":" + lineNumber + ": invalid pattern \"" + trimSpace(line) + "\": " + reason);
    }

    /** One line as Docker's ignore file reader and then its matcher read it. */
    private static Rule readLine(String line, boolean windows)
            throws GoRegexp.InvalidRegexpException, GoGlob.BadPatternException {
        line = trimSpace(line);
        if (line.isEmpty()) {
            return null;
        }
        if (windows) {
            // On Windows a backslash is a path separator, never an escape.
            line = line.replace('\\', '/');
        }
        boolean exclusion = line.startsWith("!");
        if (exclusion) {
            line = trimSpace(line.substring(1));
        }
        if (!line.isEmpty()) {
            line = clean(line);
            // A leading slash is redundant: every pattern is relative to the context root.
            if (line.length() > 1 && line.charAt(0) == '/') {
                line = line.substring(1);
            }
        }
        // The matcher cleans the pattern again, "!" included, and reads the "!" anew, so "!/" is the
        // illegal "!" and "/!a" re-includes "a".
        line = trimSpace(exclusion ? "!" + line : line);
        if (line.isEmpty()) {
            return null;
        }
        line = clean(line);
        exclusion = line.startsWith("!");
        if (exclusion) {
            if (line.length() == 1) {
                throw new GoRegexp.InvalidRegexpException("illegal exclusion pattern: \"!\"");
            }
            line = line.substring(1);
        }
        return compile(line, exclusion);
    }

    /** Lexically cleans a path the way Go's {@code filepath.Clean} does. */
    static String clean(String path) {
        if (path.isEmpty()) {
            return ".";
        }
        boolean rooted = path.startsWith("/");
        List<String> parts = new ArrayList<>();
        for (String part : path.split("/", -1)) {
            if (part.isEmpty() || part.equals(".")) {
                continue;
            }
            if (part.equals("..")) {
                if (!parts.isEmpty() && !parts.get(parts.size() - 1).equals("..")) {
                    parts.remove(parts.size() - 1);
                } else if (!rooted) {
                    parts.add(part);
                }
                continue;
            }
            parts.add(part);
        }
        String cleaned = (rooted ? "/" : "") + String.join("/", parts);
        return cleaned.isEmpty() ? "." : cleaned;
    }

    /** Translates one pattern into a matcher, failing if Docker would reject it. */
    private static Rule compile(String cleaned, boolean exclusion)
            throws GoRegexp.InvalidRegexpException, GoGlob.BadPatternException {
        // Docker checks the syntax with Go's filepath.Match against ".".
        GoGlob.match(cleaned, ".");
        StringBuilder regex = new StringBuilder("^");
        MatchType matchType = MatchType.EXACT;
        int[] chars = cleaned.codePoints().toArray();
        int position = 0;
        for (int index = 0; position < chars.length; index++) {
            int c = chars[position++];
            if (c == '*' && position < chars.length && chars[position] == '*') {
                position++;
                // "**/" behaves like "**".
                if (position < chars.length && chars[position] == '/') {
                    position++;
                }
                if (position == chars.length && matchType == MatchType.EXACT) {
                    matchType = MatchType.PREFIX;
                } else if (position == chars.length) {
                    regex.append(".*");
                    matchType = MatchType.REGEX;
                } else {
                    regex.append("(.*/)?");
                    matchType = MatchType.REGEX;
                }
                if (index == 0) {
                    matchType = MatchType.SUFFIX;
                }
            } else if (c == '*') {
                regex.append("[^/]*");
                matchType = MatchType.REGEX;
            } else if (c == '?') {
                regex.append("[^/]");
                matchType = MatchType.REGEX;
            } else if (LITERAL_REGEX_CHARS.indexOf(c) >= 0) {
                regex.append('\\').appendCodePoint(c);
            } else if (c == '\\') {
                if (position < chars.length) {
                    regex.append('\\').appendCodePoint(chars[position++]);
                    matchType = MatchType.REGEX;
                } else {
                    regex.append('\\');
                }
            } else if (c == '[' || c == ']') {
                regex.appendCodePoint(c);
                matchType = MatchType.REGEX;
            } else {
                regex.appendCodePoint(c);
            }
        }
        if (matchType != MatchType.REGEX) {
            return new Rule(cleaned, exclusion, matchType, null);
        }
        // Docker's regexp is a Go one. Translate it so that it matches the same paths in Java.
        return new Rule(cleaned, exclusion, matchType, GoRegexp.compile(regex.append('$').toString()));
    }

    /** Go's strings.TrimSpace. */
    private static String trimSpace(String text) {
        int start = 0;
        int end = text.length();
        while (start < end && isGoSpace(text.charAt(start))) {
            start++;
        }
        while (end > start && isGoSpace(text.charAt(end - 1))) {
            end--;
        }
        return text.substring(start, end);
    }

    /** Go's unicode.IsSpace. */
    private static boolean isGoSpace(char c) {
        switch (c) {
            case '\t': case '\n': case 0x0B: case '\f': case '\r': case ' ': case 0x85: case 0xA0:
            case 0x1680: case 0x2028: case 0x2029: case 0x202F: case 0x205F: case 0x3000:
                return true;
            default:
                return c >= 0x2000 && c <= 0x200A;
        }
    }

    /**
     * Returns {@code path} relative to the context root with {@code /} separators, or {@code null}
     * when it lies outside the context.
     */
    String relative(Path path) {
        Path absolute = path.toAbsolutePath().normalize();
        if (!absolute.startsWith(contextRoot)) {
            return null;
        }
        String relative = contextRoot.relativize(absolute).toString().replace(File.separatorChar, '/');
        return relative.isEmpty() ? "." : relative;
    }

    /**
     * Matches a context-relative path the way BuildKit does while it walks the context.
     *
     * @param parent per rule, whether it matched the parent directory ({@code null} for an entry at
     *     the context root). A rule that matched a parent applies to every entry below it, and one
     *     skipped at the parent is checked against the entry itself only.
     * @param results receives, per rule, whether it matched, to pass on to the entry's children
     * @return whether the path is excluded
     */
    boolean match(String relative, boolean[] parent, boolean[] results) {
        boolean excluded = false;
        for (int i = 0; i < rules.size(); i++) {
            Rule rule = rules.get(i);
            boolean matched = parent != null && parent[i];
            if (!matched) {
                // An exclusion can only change an excluded path, an inclusion an included one.
                if (rule.exclusion != excluded) {
                    results[i] = false;
                    continue;
                }
                matched = rule.matches(relative);
            }
            results[i] = matched;
            if (matched) {
                excluded = !rule.exclusion;
            }
        }
        return excluded;
    }

    /** Whether a context-relative path is excluded, given the directories above it. */
    boolean excludes(String relative) {
        if (relative.equals(".")) {
            // Docker never excludes the context root itself.
            return false;
        }
        String[] parts = relative.split("/", -1);
        boolean[] parent = null;
        for (int depth = 1; depth < parts.length; depth++) {
            boolean[] results = new boolean[rules.size()];
            match(String.join("/", Arrays.copyOf(parts, depth)), parent, results);
            parent = results;
        }
        return match(relative, parent, new boolean[rules.size()]);
    }

    /**
     * Whether an entry can be part of a build context: a regular file, a directory or a symlink. A
     * socket cannot be archived, and reading a FIFO or a device would block or never end, so those are
     * left out.
     */
    static boolean isContextFileType(Path path) {
        return Files.isRegularFile(path, LinkOption.NOFOLLOW_LINKS)
                || Files.isDirectory(path, LinkOption.NOFOLLOW_LINKS)
                || Files.isSymbolicLink(path);
    }

    /** Whether a later {@code !} rule could re-include something inside an excluded directory. */
    boolean mayIncludeBelow(String relativeDir) {
        if (!hasExclusions) {
            return false;
        }
        if (!onlyPrefixExclusions) {
            return true;
        }
        String dirSlash = relativeDir + "/";
        for (Rule rule : rules) {
            if (rule.exclusion && (rule.withoutTrailingGlob() + "/").startsWith(dirSlash)) {
                return true;
            }
        }
        return false;
    }

    /**
     * Lists every entry of a source that the rules keep, sorted as {@link Path#compareTo} orders
     * them, which is the order of the unfiltered archive. Symlinks are kept as links and never
     * followed, and a source outside the context root is not filtered at all.
     */
    List<Path> contextEntries(Path source) throws IOException {
        String relative = relative(source);
        boolean[] parent = null;
        if (relative != null && !relative.equals(".")) {
            // Match the directories above the source as BuildKit's walk from the context root would.
            String[] parts = relative.split("/", -1);
            for (int depth = 1; depth < parts.length; depth++) {
                String ancestor = String.join("/", Arrays.copyOf(parts, depth));
                boolean[] results = new boolean[rules.size()];
                boolean excluded = match(ancestor, parent, results);
                parent = results;
                if (excluded && !mayIncludeBelow(ancestor)) {
                    return Collections.emptyList();
                }
            }
        }
        Set<Path> entries = new HashSet<>();
        walk(source, relative, parent, Collections.emptyList(), entries);
        List<Path> sorted = new ArrayList<>(entries);
        Collections.sort(sorted);
        return sorted;
    }

    private void walk(Path path, String relative, boolean[] parent, List<Path> pending, Set<Path> entries)
            throws IOException {
        if (!isContextFileType(path)) {
            return;
        }
        boolean isDir = Files.isDirectory(path, LinkOption.NOFOLLOW_LINKS);
        boolean excluded = false;
        boolean[] results = null;
        if (relative != null && !relative.equals(".")) {
            results = new boolean[rules.size()];
            excluded = match(relative, parent, results);
        }
        List<Path> childPending;
        if (excluded) {
            if (!isDir || !mayIncludeBelow(relative)) {
                return;
            }
            // An excluded directory is archived only if something below it is re-included.
            childPending = new ArrayList<>(pending);
            childPending.add(path);
        } else {
            entries.addAll(pending);
            entries.add(path);
            childPending = Collections.emptyList();
        }
        if (!isDir) {
            return;
        }
        List<Path> children = new ArrayList<>();
        try (Stream<Path> list = Files.list(path)) {
            list.forEach(children::add);
        }
        Collections.sort(children);
        for (Path child : children) {
            String name = child.getFileName().toString();
            String childRelative = relative == null ? null : relative.equals(".") ? name : relative + "/" + name;
            walk(child, childRelative, results, childPending, entries);
        }
    }
}
