// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.stream.Stream;

/**
 * Go's {@code filepath.Match} and {@code filepath.Glob}, which Docker uses for {@code .dockerignore}
 * syntax checks and {@code COPY} sources.
 *
 * <p>Matching works on UTF-8 bytes, as Go does. A malformed part of a pattern is reported only when
 * matching reaches it, so the matcher follows Go's step by step rather than checking the whole
 * pattern up front.
 */
final class GoGlob {
    /** Raised for a pattern Go reports as {@code filepath.ErrBadPattern}. */
    static final class BadPatternException extends Exception {
        private static final long serialVersionUID = 1L;

        BadPatternException() {
            super("syntax error in pattern");
        }
    }

    private static final boolean WINDOWS = File.separatorChar == '\\';
    private static final byte SEPARATOR = (byte) File.separatorChar;
    private static final int RUNE_ERROR = 0xFFFD;

    private final byte[] pattern;
    private final byte[] name;
    // Set by readClassChar: the position after the character it read.
    private int next;

    private GoGlob(byte[] pattern, byte[] name) {
        this.pattern = pattern;
        this.name = name;
    }

    /**
     * Reports whether {@code name} matches the shell pattern {@code pattern}.
     *
     * @throws BadPatternException if matching reaches a malformed part of the pattern
     */
    static boolean match(String pattern, String name) throws BadPatternException {
        return new GoGlob(pattern.getBytes(StandardCharsets.UTF_8), name.getBytes(StandardCharsets.UTF_8)).match();
    }

    private boolean match() throws BadPatternException {
        int p = 0;
        int n = 0;
        patterns:
        while (p < pattern.length) {
            boolean star = false;
            while (p < pattern.length && pattern[p] == '*') {
                p++;
                star = true;
            }
            int chunkStart = p;
            int chunkEnd = scanChunk(p);
            p = chunkEnd;
            if (star && chunkStart == chunkEnd) {
                // A trailing * matches the rest of the name unless it holds a separator.
                for (int i = n; i < name.length; i++) {
                    if (name[i] == SEPARATOR) {
                        return false;
                    }
                }
                return true;
            }
            int rest = matchChunk(chunkStart, chunkEnd, n);
            if (rest >= 0 && (rest == name.length || p < pattern.length)) {
                n = rest;
                continue;
            }
            if (star) {
                for (int i = n; i < name.length && name[i] != SEPARATOR; i++) {
                    rest = matchChunk(chunkStart, chunkEnd, i + 1);
                    if (rest >= 0) {
                        if (p == pattern.length && rest < name.length) {
                            continue;
                        }
                        n = rest;
                        continue patterns;
                    }
                }
            }
            return false;
        }
        return n == name.length;
    }

    private int scanChunk(int start) {
        boolean inRange = false;
        for (int i = start; i < pattern.length; i++) {
            switch (pattern[i]) {
                case '\\':
                    if (!WINDOWS && i + 1 < pattern.length) {
                        i++;
                    }
                    break;
                case '[':
                    inRange = true;
                    break;
                case ']':
                    inRange = false;
                    break;
                case '*':
                    if (!inRange) {
                        return i;
                    }
                    break;
                default:
                    break;
            }
        }
        return pattern.length;
    }

    /** Matches one chunk at {@code s}; returns the position after it, or -1 if it does not match. */
    private int matchChunk(int chunk, int end, int s) throws BadPatternException {
        boolean failed = false;
        while (chunk < end) {
            failed = failed || s >= name.length;
            byte c = pattern[chunk];
            if (c == '[') {
                int rune = 0;
                if (!failed) {
                    int[] decoded = decodeRune(name, s, name.length);
                    rune = decoded[0];
                    s += decoded[1];
                }
                chunk++;
                boolean negated = chunk < end && pattern[chunk] == '^';
                if (negated) {
                    chunk++;
                }
                boolean matched = false;
                int ranges = 0;
                while (true) {
                    if (chunk < end && pattern[chunk] == ']' && ranges > 0) {
                        chunk++;
                        break;
                    }
                    int low = readClassChar(chunk, end);
                    chunk = next;
                    int high = low;
                    if (pattern[chunk] == '-') {
                        high = readClassChar(chunk + 1, end);
                        chunk = next;
                    }
                    matched = matched || (low <= rune && rune <= high);
                    ranges++;
                }
                failed = failed || matched == negated;
            } else if (c == '?') {
                if (!failed) {
                    failed = name[s] == SEPARATOR;
                    s += decodeRune(name, s, name.length)[1];
                }
                chunk++;
            } else {
                if (c == '\\' && !WINDOWS) {
                    chunk++;
                    if (chunk >= end) {
                        throw new BadPatternException();
                    }
                }
                if (!failed) {
                    failed = pattern[chunk] != name[s];
                    s++;
                }
                chunk++;
            }
        }
        return failed ? -1 : s;
    }

    /** Go's getEsc: reads one bracket expression character and sets {@link #next} after it. */
    private int readClassChar(int chunk, int end) throws BadPatternException {
        if (chunk >= end || pattern[chunk] == '-' || pattern[chunk] == ']') {
            throw new BadPatternException();
        }
        if (pattern[chunk] == '\\' && !WINDOWS) {
            chunk++;
            if (chunk >= end) {
                throw new BadPatternException();
            }
        }
        int[] decoded = decodeRune(pattern, chunk, end);
        next = chunk + decoded[1];
        if ((decoded[0] == RUNE_ERROR && decoded[1] == 1) || next >= end) {
            throw new BadPatternException();
        }
        return decoded[0];
    }

    /** Go's utf8.DecodeRune: the rune at {@code start} and its length in bytes. */
    private static int[] decodeRune(byte[] bytes, int start, int end) {
        if (start >= end) {
            return new int[] {RUNE_ERROR, 0};
        }
        int first = bytes[start] & 0xFF;
        if (first < 0x80) {
            return new int[] {first, 1};
        }
        int size = first >= 0xF0 ? 4 : first >= 0xE0 ? 3 : 2;
        if (start + size > end) {
            return new int[] {RUNE_ERROR, 1};
        }
        String text = new String(bytes, start, size, StandardCharsets.UTF_8);
        int rune = text.codePointAt(0);
        boolean valid = Character.charCount(rune) == text.length()
                && Arrays.equals(text.getBytes(StandardCharsets.UTF_8), Arrays.copyOfRange(bytes, start, start + size));
        return valid ? new int[] {rune, size} : new int[] {RUNE_ERROR, 1};
    }

    /**
     * Go's {@code filepath.Glob}: the names of the files matching {@code pattern}, or an empty list.
     *
     * @throws BadPatternException if the pattern is malformed
     */
    static List<String> glob(String pattern) throws BadPatternException, IOException {
        match(pattern, "");
        if (!hasMeta(pattern)) {
            return Files.exists(Paths.get(pattern), LinkOption.NOFOLLOW_LINKS)
                    ? List.of(pattern)
                    : List.of();
        }
        int split = pattern.lastIndexOf(File.separatorChar) + 1;
        String dir = cleanGlobPath(pattern.substring(0, split));
        String file = pattern.substring(split);
        List<String> matches = new ArrayList<>();
        if (!hasMeta(dir)) {
            globDir(dir, file, matches);
            return matches;
        }
        if (dir.equals(pattern)) {
            throw new BadPatternException();
        }
        for (String directory : glob(dir)) {
            globDir(directory, file, matches);
        }
        return matches;
    }

    private static void globDir(String dir, String pattern, List<String> matches)
            throws BadPatternException, IOException {
        Path directory = Paths.get(dir);
        if (!Files.isDirectory(directory)) {
            return;
        }
        List<String> names = new ArrayList<>();
        try (Stream<Path> children = Files.list(directory)) {
            children.forEach(child -> names.add(child.getFileName().toString()));
        } catch (IOException | java.io.UncheckedIOException e) {
            // Like Go's filepath.Glob, a directory that cannot be read has no matches.
            return;
        }
        names.sort(GoGlob::compareBytes);
        for (String child : names) {
            if (match(pattern, child)) {
                matches.add(directory.resolve(child).normalize().toString());
            }
        }
    }

    private static String cleanGlobPath(String path) {
        if (path.isEmpty()) {
            return ".";
        }
        if (path.equals(File.separator)) {
            return path;
        }
        return path.substring(0, path.length() - 1);
    }

    /** Escapes the characters {@link #glob} would read as a pattern. Windows has no glob escape. */
    static String escape(String path) {
        if (WINDOWS) {
            return path;
        }
        StringBuilder escaped = new StringBuilder();
        for (int i = 0; i < path.length(); i++) {
            char c = path.charAt(i);
            if ("*?[\\".indexOf(c) >= 0) {
                escaped.append('\\');
            }
            escaped.append(c);
        }
        return escaped.toString();
    }

    private static boolean hasMeta(String path) {
        String magic = WINDOWS ? "*?[" : "*?[\\";
        for (int i = 0; i < path.length(); i++) {
            if (magic.indexOf(path.charAt(i)) >= 0) {
                return true;
            }
        }
        return false;
    }

    /** Orders names as Go sorts strings: by their UTF-8 bytes. */
    static int compareBytes(String a, String b) {
        return Arrays.compareUnsigned(a.getBytes(StandardCharsets.UTF_8), b.getBytes(StandardCharsets.UTF_8));
    }
}
