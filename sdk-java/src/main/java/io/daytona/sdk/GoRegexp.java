// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.regex.Matcher;
import java.util.regex.Pattern;
import java.util.regex.PatternSyntaxException;

/**
 * Translates the Go regexp Docker builds for a {@code .dockerignore} pattern into a
 * {@link Pattern} that matches the same paths.
 *
 * <p>Only the syntax that can reach Docker's regexp is handled: Docker escapes {@code .}, {@code +},
 * {@code (}, {@code )} and {@code $}, but brackets, escapes, {@code |}, {@code {n,m}} and {@code ^}
 * reach it as they are. Java spells several of these differently ({@code .} skips more line
 * terminators, {@code \s} includes {@code \v}, {@code [[:alpha:]]} is not a POSIX class), so
 * everything is translated explicitly. Unicode classes ({@code \p}) are not supported, so a pattern
 * using one is rejected.
 */
final class GoRegexp {
    /** Raised for a regexp Go rejects or that has no Java equivalent. */
    static final class InvalidRegexpException extends Exception {
        private static final long serialVersionUID = 1L;

        InvalidRegexpException(String message) {
            super(message);
        }
    }

    private static final Map<String, int[][]> POSIX_CLASSES = new HashMap<>();
    private static final Map<Character, int[][]> PERL_CLASSES = new HashMap<>();
    private static final Map<Character, Integer> CONTROL_ESCAPES = new HashMap<>();
    private static final Map<Character, String> ASSERTIONS = new HashMap<>();
    private static final String WORD = "[0-9A-Za-z_]";
    // Matches nothing.
    private static final String NEVER = "(?:(?!))";
    // Go's limit on repetition counts.
    private static final int MAX_REPEAT = 1000;
    private static final int MAX_RUNE = 0x10FFFF;
    private static final Pattern REPEAT = Pattern.compile("(0|[1-9][0-9]*)(,(0|[1-9][0-9]*)?)?\\}");
    private static final Pattern HEX_BRACED = Pattern.compile("\\{([0-9A-Fa-f]+)\\}");

    static {
        POSIX_CLASSES.put("alnum", new int[][] {{0x30, 0x39}, {0x41, 0x5a}, {0x61, 0x7a}});
        POSIX_CLASSES.put("alpha", new int[][] {{0x41, 0x5a}, {0x61, 0x7a}});
        POSIX_CLASSES.put("ascii", new int[][] {{0x00, 0x7f}});
        POSIX_CLASSES.put("blank", new int[][] {{0x09, 0x09}, {0x20, 0x20}});
        POSIX_CLASSES.put("cntrl", new int[][] {{0x00, 0x1f}, {0x7f, 0x7f}});
        POSIX_CLASSES.put("digit", new int[][] {{0x30, 0x39}});
        POSIX_CLASSES.put("graph", new int[][] {{0x21, 0x7e}});
        POSIX_CLASSES.put("lower", new int[][] {{0x61, 0x7a}});
        POSIX_CLASSES.put("print", new int[][] {{0x20, 0x7e}});
        POSIX_CLASSES.put("punct", new int[][] {{0x21, 0x2f}, {0x3a, 0x40}, {0x5b, 0x60}, {0x7b, 0x7e}});
        POSIX_CLASSES.put("space", new int[][] {{0x09, 0x0d}, {0x20, 0x20}});
        POSIX_CLASSES.put("upper", new int[][] {{0x41, 0x5a}});
        POSIX_CLASSES.put("word", new int[][] {{0x30, 0x39}, {0x41, 0x5a}, {0x61, 0x7a}, {0x5f, 0x5f}});
        POSIX_CLASSES.put("xdigit", new int[][] {{0x30, 0x39}, {0x41, 0x46}, {0x61, 0x66}});
        PERL_CLASSES.put('d', POSIX_CLASSES.get("digit"));
        // Go's \s is narrower than POSIX space: it leaves out \v.
        PERL_CLASSES.put('s', new int[][] {{0x09, 0x0a}, {0x0c, 0x0d}, {0x20, 0x20}});
        PERL_CLASSES.put('w', POSIX_CLASSES.get("word"));
        CONTROL_ESCAPES.put('a', 0x07);
        CONTROL_ESCAPES.put('f', 0x0c);
        CONTROL_ESCAPES.put('n', 0x0a);
        CONTROL_ESCAPES.put('r', 0x0d);
        CONTROL_ESCAPES.put('t', 0x09);
        CONTROL_ESCAPES.put('v', 0x0b);
        // Grouped, so that a repetition can apply to them as in Go.
        ASSERTIONS.put('A', "(?:\\A)");
        ASSERTIONS.put('z', "(?:\\z)");
        // Go's word boundaries are ASCII only.
        ASSERTIONS.put('b', "(?:(?<=" + WORD + ")(?!" + WORD + ")|(?<!" + WORD + ")(?=" + WORD + "))");
        ASSERTIONS.put('B', "(?:(?<=" + WORD + ")(?=" + WORD + ")|(?<!" + WORD + ")(?!" + WORD + "))");
    }

    // What the next repetition operator applies to: nothing, an atom, a repetition (which Go
    // rejects), or a repetition followed by an empty \Q\E (which Go accepts and repeats again).
    private enum Last { NONE, ATOM, REPEAT, REPEAT_AGAIN }

    private final int[] regex;
    private int pos;
    private final StringBuilder out = new StringBuilder();
    private Last last = Last.NONE;
    // Where the last atom starts in the output, and where each open group starts.
    private int atomStart;
    private final ArrayDeque<Integer> groups = new ArrayDeque<>();

    private GoRegexp(String regex) {
        this.regex = regex.codePoints().toArray();
    }

    /**
     * Compiles a Go regexp as Docker builds it into the equivalent Java pattern.
     *
     * @throws InvalidRegexpException if Go rejects the regexp, or it has no Java equivalent
     */
    static Pattern compile(String regex) throws InvalidRegexpException {
        String translated = new GoRegexp(regex).translate();
        try {
            return Pattern.compile(translated);
        } catch (PatternSyntaxException e) {
            throw new InvalidRegexpException(e.getDescription());
        }
    }

    private String translate() throws InvalidRegexpException {
        while (pos < regex.length) {
            int c = regex[pos++];
            switch (c) {
                case '[':
                    atom(translateClass());
                    break;
                case '\\':
                    translateEscape();
                    break;
                case '{':
                    translateBrace();
                    break;
                case '*':
                case '?':
                    repeat(String.valueOf((char) c));
                    break;
                case '|':
                    emit("|", Last.NONE);
                    break;
                case '(':
                    groups.push(out.length());
                    emit("(?:", Last.NONE);
                    break;
                case ')':
                    if (groups.isEmpty()) {
                        throw new InvalidRegexpException("unexpected )");
                    }
                    int start = groups.pop();
                    emit(")", Last.ATOM);
                    atomStart = start;
                    break;
                case '^':
                    atom("(?:\\A)");
                    break;
                case '$':
                    atom("(?:\\z)");
                    break;
                case '.':
                    // Go's "." matches any character but a newline.
                    atom("[^\\n]");
                    break;
                default:
                    atom(literal(c));
            }
        }
        return out.toString();
    }

    private void emit(String fragment, Last kind) {
        out.append(fragment);
        last = kind;
    }

    private void atom(String fragment) {
        atomStart = out.length();
        emit(fragment, Last.ATOM);
    }

    private void repeat(String operator) throws InvalidRegexpException {
        if (last == Last.NONE) {
            throw new InvalidRegexpException("missing argument to repetition operator");
        }
        if (last == Last.REPEAT) {
            throw new InvalidRegexpException("invalid nested repetition operator");
        }
        if (last == Last.REPEAT_AGAIN) {
            // Go repeats the repetition as a whole; Java needs a group for that.
            out.insert(atomStart, "(?:").append(')');
        }
        emit(operator, Last.REPEAT);
    }

    private String rest() {
        return new String(regex, pos, regex.length - pos);
    }

    private int peek() {
        return pos < regex.length ? regex[pos] : -1;
    }

    /** A Go repetition; any other "{", including one whose count has a leading zero, is a literal. */
    private void translateBrace() throws InvalidRegexpException {
        Matcher m = REPEAT.matcher(rest());
        if (!m.lookingAt()) {
            atom("\\{");
            return;
        }
        String text = m.group();
        pos += text.codePointCount(0, text.length());
        long low = parseCount(m.group(1));
        Long high = m.group(2) == null ? Long.valueOf(low) : m.group(3) == null ? null : parseCount(m.group(3));
        if (low > MAX_REPEAT || (high != null && (high > MAX_REPEAT || high < low))) {
            throw new InvalidRegexpException("invalid repeat count {" + text);
        }
        repeat("{" + text);
    }

    private static long parseCount(String digits) {
        return digits.length() > 9 ? Long.MAX_VALUE : Long.parseLong(digits);
    }

    private void translateEscape() throws InvalidRegexpException {
        int c = peek();
        if (c < 0) {
            throw new InvalidRegexpException("trailing backslash at end of expression");
        }
        Integer code = escapedChar();
        if (code != null) {
            atom(literal(code));
        } else if (c < 0x80 && PERL_CLASSES.containsKey(Character.toLowerCase((char) c))) {
            pos++;
            int[][] set = PERL_CLASSES.get(Character.toLowerCase((char) c));
            List<int[][]> complements = new ArrayList<>();
            List<int[]> ranges = new ArrayList<>();
            if (Character.isUpperCase(c)) {
                complements.add(set);
            } else {
                addAll(ranges, set);
            }
            atom(classOf(ranges, complements, false));
        } else if (c < 0x80 && ASSERTIONS.containsKey((char) c)) {
            pos++;
            atom(ASSERTIONS.get((char) c));
        } else if (c == 'Q') {
            pos++;
            StringBuilder literal = new StringBuilder();
            while (pos < regex.length && !(regex[pos] == '\\' && pos + 1 < regex.length && regex[pos + 1] == 'E')) {
                literal.append(literal(regex[pos++]));
            }
            if (pos < regex.length) {
                pos += 2;
            }
            if (literal.length() > 0) {
                atom(literal.toString());
            } else if (last == Last.REPEAT) {
                last = Last.REPEAT_AGAIN;
            }
        } else {
            throw new InvalidRegexpException("unsupported escape \\" + new String(Character.toChars(c)));
        }
    }

    /** Reads the escape after a backslash when it stands for a single character, or returns null. */
    private Integer escapedChar() throws InvalidRegexpException {
        int c = peek();
        if (c < 0x80 && CONTROL_ESCAPES.containsKey((char) c)) {
            pos++;
            return CONTROL_ESCAPES.get((char) c);
        }
        if (c == 'x') {
            pos++;
            return hexEscape();
        }
        if (c >= '0' && c <= '7') {
            int start = pos;
            while (pos < regex.length && pos - start < 3 && regex[pos] >= '0' && regex[pos] <= '7') {
                pos++;
            }
            String digits = new String(regex, start, pos - start);
            // A single non-zero digit would be a backreference, which Go does not support.
            if (digits.length() == 1 && !digits.equals("0")) {
                throw new InvalidRegexpException("invalid escape \\" + digits);
            }
            return Integer.parseInt(digits, 8);
        }
        if ((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
            return null;
        }
        if (c >= 0x80) {
            throw new InvalidRegexpException("invalid escape \\" + new String(Character.toChars(c)));
        }
        pos++;
        return c;
    }

    private int hexEscape() throws InvalidRegexpException {
        Matcher braced = HEX_BRACED.matcher(rest());
        String digits;
        if (braced.lookingAt()) {
            digits = braced.group(1);
            pos += braced.group().length();
        } else if (pos + 1 < regex.length && isHex(regex[pos]) && isHex(regex[pos + 1])) {
            digits = new String(regex, pos, 2);
            pos += 2;
        } else {
            throw new InvalidRegexpException("invalid escape \\x");
        }
        if (digits.length() > 8 || Long.parseLong(digits, 16) > MAX_RUNE) {
            throw new InvalidRegexpException("invalid escape \\x");
        }
        return Integer.parseInt(digits, 16);
    }

    private static boolean isHex(int c) {
        return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F');
    }

    /** Translates a Go bracket expression, starting after its "[". */
    private String translateClass() throws InvalidRegexpException {
        boolean negated = peek() == '^';
        if (negated) {
            pos++;
        }
        List<int[]> ranges = new ArrayList<>();
        List<int[][]> complements = new ArrayList<>();
        boolean first = true;
        while (true) {
            if (pos >= regex.length) {
                throw new InvalidRegexpException("missing closing ]");
            }
            if (!first && regex[pos] == ']') {
                pos++;
                return classOf(ranges, complements, negated);
            }
            first = false;
            if (namedClass(ranges, complements) || perlClass(ranges, complements)) {
                continue;
            }
            int low = classChar();
            int high = low;
            if (pos + 1 < regex.length && regex[pos] == '-' && regex[pos + 1] != ']') {
                pos++;
                high = classChar();
                if (high < low) {
                    throw new InvalidRegexpException("invalid character class range");
                }
            }
            ranges.add(new int[] {low, high});
        }
    }

    private boolean namedClass(List<int[]> ranges, List<int[][]> complements) throws InvalidRegexpException {
        if (pos + 1 >= regex.length || regex[pos] != '[' || regex[pos + 1] != ':') {
            return false;
        }
        String rest = rest();
        int end = rest.indexOf(":]", 2);
        if (end < 0) {
            return false;
        }
        String name = rest.substring(2, end);
        String className = name.startsWith("^") ? name.substring(1) : name;
        int[][] set = POSIX_CLASSES.get(className);
        if (set == null) {
            throw new InvalidRegexpException("unsupported character class [:" + name + ":]");
        }
        pos += rest.codePointCount(0, end + 2);
        if (name.startsWith("^")) {
            complements.add(set);
        } else {
            addAll(ranges, set);
        }
        return true;
    }

    private boolean perlClass(List<int[]> ranges, List<int[][]> complements) {
        if (pos + 1 >= regex.length || regex[pos] != '\\' || "dDsSwW".indexOf(regex[pos + 1]) < 0) {
            return false;
        }
        char escape = (char) regex[pos + 1];
        pos += 2;
        int[][] set = PERL_CLASSES.get(Character.toLowerCase(escape));
        if (Character.isUpperCase(escape)) {
            complements.add(set);
        } else {
            addAll(ranges, set);
        }
        return true;
    }

    private int classChar() throws InvalidRegexpException {
        if (pos >= regex.length) {
            throw new InvalidRegexpException("missing closing ]");
        }
        int c = regex[pos++];
        if (c != '\\') {
            return c;
        }
        Integer code = escapedChar();
        if (code == null) {
            throw new InvalidRegexpException("unsupported escape \\" + new String(Character.toChars(peek()))
                    + " in a character class");
        }
        return code;
    }

    /** A class holding {@code ranges} plus the complement of each set in {@code complements}. */
    private static String classOf(List<int[]> ranges, List<int[][]> complements, boolean negated) {
        String body = classBody(ranges.toArray(new int[0][]));
        if (complements.isEmpty()) {
            return negated ? "[^" + body + "]" : "[" + body + "]";
        }
        // A class cannot hold a negated set in every Java version alike, so spell it out.
        StringBuilder result = new StringBuilder("(?:");
        if (negated) {
            if (!body.isEmpty()) {
                result.append("(?![").append(body).append("])");
            }
            for (int[][] set : complements) {
                result.append("(?=[").append(classBody(set)).append("])");
            }
            return result.append("(?s:.))").toString();
        }
        List<String> alternatives = new ArrayList<>();
        if (!body.isEmpty()) {
            alternatives.add("[" + body + "]");
        }
        for (int[][] set : complements) {
            alternatives.add("[^" + classBody(set) + "]");
        }
        return result.append(String.join("|", alternatives)).append(")").toString();
    }

    private static String classBody(int[][] ranges) {
        StringBuilder body = new StringBuilder();
        for (int[] range : ranges) {
            body.append(literal(range[0]));
            if (range[1] != range[0]) {
                body.append('-').append(literal(range[1]));
            }
        }
        return body.toString();
    }

    private static void addAll(List<int[]> ranges, int[][] set) {
        for (int[] range : set) {
            ranges.add(range);
        }
    }

    private static String literal(int code) {
        return String.format(Locale.ROOT, "\\x{%x}", code);
    }
}
