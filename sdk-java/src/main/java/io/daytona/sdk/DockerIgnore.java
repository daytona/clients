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
import java.nio.file.attribute.BasicFileAttributes;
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
    private final Path realContextRoot;
    private final List<Rule> rules;
    private final boolean hasExclusions;
    private final boolean onlyPrefixExclusions;

    private DockerIgnore(Path contextRoot, List<Rule> rules) {
        this.contextRoot = contextRoot;
        this.realContextRoot = realPath(contextRoot);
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
     *
     * <p>Links in the parent directories of {@code path} are resolved first and the result is taken
     * against the resolved context root, so a path that reaches a file through a linked directory gets
     * the name the file has in the context. The last element is not resolved: a link is named by
     * itself.
     */
    String relative(Path path) {
        Path absolute = path.toAbsolutePath().normalize();
        if (absolute.equals(contextRoot)) {
            return ".";
        }
        Path parent = absolute.getParent();
        Path name = absolute.getFileName();
        if (parent == null || name == null) {
            return relativeTo(absolute, contextRoot);
        }
        return relativeTo(realPath(parent).resolve(name.toString()), realContextRoot);
    }

    /**
     * Every name {@code path} has in the context: the one {@link #relative} returns and the one it
     * is written with. A source is left out when the rules exclude either name, since Docker sends it
     * under neither. Empty when {@code path} lies outside the context.
     */
    List<String> relatives(Path path) {
        List<String> names = new ArrayList<>(2);
        String resolved = relative(path);
        if (resolved != null) {
            names.add(resolved);
        }
        String written = relativeTo(path.toAbsolutePath().normalize(), contextRoot);
        if (written != null && !written.equals(resolved)) {
            names.add(written);
        }
        return names;
    }

    private static String relativeTo(Path absolute, Path root) {
        String relative;
        if (absolute.startsWith(root)) {
            relative = root.relativize(absolute).toString().replace(File.separatorChar, '/');
        } else {
            // On a case-insensitive file system the two can name the same directory in different
            // cases, for example through a link whose target spells the context in another case.
            relative = relativeBySameFile(absolute, root);
            if (relative == null) {
                return null;
            }
        }
        return relative.isEmpty() || relative.equals(".") ? "." : onDiskRelative(root, relative);
    }

    /**
     * Finds {@code root} among {@code absolute} and its parent directories by file identity, and
     * returns {@code absolute} relative to it. {@code absolute} itself is not followed if it is a
     * link.
     */
    static String relativeBySameFile(Path absolute, Path root) {
        if (!Files.isDirectory(root)) {
            return null;
        }
        if (!Files.isSymbolicLink(absolute) && sameFile(absolute, root, true)) {
            return ".";
        }
        for (Path directory = absolute.getParent(); directory != null; directory = directory.getParent()) {
            if (sameFile(directory, root, true)) {
                return directory.relativize(absolute).toString().replace(File.separatorChar, '/');
            }
        }
        return null;
    }

    /** Reads the device and inode of a file, or {@code null} when the platform reports none. */
    interface IdentityReader {
        long[] read(Path path, boolean follow);
    }

    /** How file identities are read; a test seam. */
    static IdentityReader identityReader = DockerIgnore::readUnixIdentity;

    // The file ID Windows reports for a file it cannot name by one: all ones.
    private static final long WINDOWS_NO_FILE_ID = -1L;

    /**
     * Whether an inode number or Windows file ID names a single file. A file system without them
     * reports 0, and Windows reports all ones for a file whose ID it cannot give.
     */
    static boolean isKnownFileId(long fileId, boolean windows) {
        return fileId != 0 && !(windows && fileId == WINDOWS_NO_FILE_ID);
    }

    private static long[] readUnixIdentity(Path path, boolean follow) {
        LinkOption[] options = follow ? new LinkOption[0] : new LinkOption[] {LinkOption.NOFOLLOW_LINKS};
        try {
            Object device = Files.getAttribute(path, "unix:dev", options);
            Object inode = Files.getAttribute(path, "unix:ino", options);
            if (device instanceof Long && inode instanceof Long) {
                return new long[] {(Long) device, (Long) inode};
            }
        } catch (IOException | RuntimeException e) {
            // No unix attribute view (Windows) or the file is gone.
        }
        return null;
    }

    /**
     * Whether the entry {@code other} may be the one {@code path} opens, for finding the name a
     * directory lists. Links are compared, not followed. Without usable file IDs on both, two entries
     * whose names differ only in case count as the same: a name that opens an entry but is not listed
     * can only be such an alias. Any other pair is compared as {@link #sameFile} does.
     */
    static boolean mayBeSameEntry(Path path, Path other, boolean sameCase) {
        if (!Files.exists(path, LinkOption.NOFOLLOW_LINKS) || !Files.exists(other, LinkOption.NOFOLLOW_LINKS)) {
            return false;
        }
        boolean windows = File.separatorChar == '\\';
        long[] pathId = identityReader.read(path, false);
        long[] otherId = identityReader.read(other, false);
        if (pathId != null && otherId != null
                && isKnownFileId(pathId[1], windows) && isKnownFileId(otherId[1], windows)) {
            return pathId[0] == otherId[0] && pathId[1] == otherId[1];
        }
        return sameCase || sameFile(path, other, false);
    }

    /**
     * Whether two paths are the same file. Their device and inode decide when both name a single
     * file; otherwise the paths are compared with every link resolved, and two entries of which one
     * is a link, compared without following it, are never the same.
     */
    static boolean sameFile(Path first, Path second, boolean follow) {
        LinkOption[] options = follow ? new LinkOption[0] : new LinkOption[] {LinkOption.NOFOLLOW_LINKS};
        BasicFileAttributes firstAttributes;
        BasicFileAttributes secondAttributes;
        try {
            firstAttributes = Files.readAttributes(first, BasicFileAttributes.class, options);
            secondAttributes = Files.readAttributes(second, BasicFileAttributes.class, options);
        } catch (IOException | RuntimeException e) {
            return false;
        }
        boolean windows = File.separatorChar == '\\';
        long[] firstId = identityReader.read(first, follow);
        long[] secondId = identityReader.read(second, follow);
        if (firstId != null && secondId != null
                && isKnownFileId(firstId[1], windows) && isKnownFileId(secondId[1], windows)) {
            return firstId[0] == secondId[0] && firstId[1] == secondId[1];
        }
        if (!follow && (firstAttributes.isSymbolicLink() || secondAttributes.isSymbolicLink())) {
            return false;
        }
        try {
            return first.toRealPath().equals(second.toRealPath());
        } catch (IOException | RuntimeException e) {
            return false;
        }
    }

    /**
     * Spells each element of {@code relative} as its directory lists it. On a case-insensitive file
     * system a path written in another case opens the same file, and the rules must see the name
     * Docker's walk would. An element that does not exist is left as written.
     */
    private static String onDiskRelative(Path root, String relative) {
        String[] parts = relative.split("/", -1);
        Path current = root;
        for (int i = 0; i < parts.length; i++) {
            parts[i] = listedName(current, parts[i]);
            current = current.resolve(parts[i]);
        }
        return String.join("/", parts);
    }

    /**
     * The name {@code directory} lists for its entry {@code name}: {@code name} itself when it is
     * listed, else the listed entry that is the same file (another case, a Windows short name or
     * another Unicode form), else {@code name}. Links are compared, not followed.
     */
    private static String listedName(Path directory, String name) {
        Path path = directory.resolve(name);
        if (!Files.exists(path, LinkOption.NOFOLLOW_LINKS) || !mayBeAlias(directory, name)) {
            return name;
        }
        List<String> entries = new ArrayList<>();
        try (Stream<Path> list = Files.list(directory)) {
            list.forEach(entry -> entries.add(entry.getFileName().toString()));
        } catch (IOException | RuntimeException e) {
            return name;
        }
        if (entries.contains(name)) {
            return name;
        }
        for (boolean sameCase : new boolean[] {true, false}) {
            for (String entry : entries) {
                if (entry.equalsIgnoreCase(name) == sameCase && mayBeSameEntry(path, directory.resolve(entry), sameCase)) {
                    return entry;
                }
            }
        }
        return name;
    }

    /**
     * Whether {@code name} may open an entry {@code directory} lists under another name. That needs a
     * case-insensitive file system, a Windows short name (which holds a {@code ~}) or a non-ASCII
     * name; an ASCII name whose other case is not the same entry is the listed name.
     */
    private static boolean mayBeAlias(Path directory, String name) {
        if (name.indexOf('~') >= 0 || !name.chars().allMatch(c -> c < 0x80)) {
            return true;
        }
        if (File.separatorChar == '\\' && (name.endsWith(".") || name.endsWith(" "))) {
            // Windows drops a trailing dot or space when it opens a name.
            return true;
        }
        StringBuilder swapped = new StringBuilder(name.length());
        name.chars().forEach(c -> swapped.append(
                Character.isUpperCase(c) ? Character.toLowerCase((char) c) : Character.toUpperCase((char) c)));
        if (swapped.toString().equals(name)) {
            return false;
        }
        return mayBeSameEntry(directory.resolve(name), directory.resolve(swapped.toString()), true);
    }

    private static Path realPath(Path path) {
        try {
            return path.toRealPath();
        } catch (IOException | SecurityException e) {
            return path.toAbsolutePath().normalize();
        }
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
     * followed, and a source outside the context root is not filtered at all. A source reached
     * through a linked directory is matched by the name of what it reaches as well as by its own (see
     * {@link #relatives}), and left out when either is excluded, as a directory walk leaves out an
     * excluded entry.
     */
    List<Path> contextEntries(Path source) throws IOException {
        List<View> views = new ArrayList<>();
        for (String relative : relatives(source)) {
            boolean[] parent = null;
            if (!relative.equals(".")) {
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
            views.add(new View(relative, parent));
        }
        Set<Path> entries = new HashSet<>();
        walk(source, views, Collections.emptyList(), entries);
        List<Path> sorted = new ArrayList<>(entries);
        Collections.sort(sorted);
        return sorted;
    }

    /**
     * A context-relative name of an entry and, per rule, whether it matched the entry's parent
     * directory ({@code null} at the context root).
     */
    private static final class View {
        final String relative;
        final boolean[] parent;

        View(String relative, boolean[] parent) {
            this.relative = relative;
            this.parent = parent;
        }
    }

    private void walk(Path path, List<View> views, List<Path> pending, Set<Path> entries) throws IOException {
        if (!isContextFileType(path)) {
            return;
        }
        boolean isDir = Files.isDirectory(path, LinkOption.NOFOLLOW_LINKS);
        // An entry is kept only when the rules keep it under each of its names.
        boolean excluded = false;
        boolean mayIncludeBelow = true;
        List<View> childViews = new ArrayList<>(views.size());
        for (View view : views) {
            if (view.relative.equals(".")) {
                childViews.add(new View(".", null));
                continue;
            }
            boolean[] results = new boolean[rules.size()];
            if (match(view.relative, view.parent, results)) {
                excluded = true;
                mayIncludeBelow = mayIncludeBelow && mayIncludeBelow(view.relative);
            }
            childViews.add(new View(view.relative, results));
        }
        List<Path> childPending;
        if (excluded) {
            if (!isDir || !mayIncludeBelow) {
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
            List<View> grandchildViews = new ArrayList<>(childViews.size());
            for (View view : childViews) {
                String relative = view.relative.equals(".") ? name : view.relative + "/" + name;
                grandchildViews.add(new View(relative, view.parent));
            }
            walk(child, grandchildViews, childPending, entries);
        }
    }
}
