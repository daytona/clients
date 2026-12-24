# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Filtering of Docker build contexts with ``.dockerignore`` rules.

Matching follows Docker's own rules (moby/patternmatcher and the BuildKit context walker), not
``.gitignore`` rules: every pattern is anchored at the context root, ``*`` and ``?`` never cross a
``/``, ``**`` spans any number of directories, a later ``!`` rule re-includes what an earlier rule
excluded, and a rule that matches a directory excludes everything below it. A pattern Docker
rejects fails the upload instead of being skipped.

Docker turns a pattern into a Go regexp, and some regexp syntax reaches it unescaped: brackets,
escapes, ``|``, ``{n,m}`` and ``^``. That is translated to the Python equivalent. Unicode classes
(``\\p``) have no equivalent in Python's ``re`` module, so a pattern using one fails the upload.
"""

from __future__ import annotations

import os
import posixpath
import re
import stat
import tarfile
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field
from enum import Enum

from ..common.errors import DaytonaValidationError

# Regexp metacharacters Docker escapes so that they match literally. Its escape table is meant to
# cover "{", "|" and "}" too but overflows for them, so those reach the regexp unescaped.
_LITERAL_REGEX_CHARS = frozenset(".+()$")
# A Go regexp repetition; any other "{" is a literal.
_REPEAT = re.compile(r"\{([0-9]+)(,([0-9]*))?\}")
# Go's limit on repetition counts.
_MAX_REPEAT = 1000
# Characters that make a pattern more than a plain path prefix.
_WILDCARD_CHARS = frozenset("*[]?^\\")
# Escapes that mean a character class in Go's regexp. With re.ASCII, Python's \d and \w match
# what Go's do; its \s also matches \v, so \s and \S are spelled out with _GO_SPACE.
_PERL_CLASS_ESCAPES = frozenset("dDsSwW")
# Go's \s.
_GO_SPACE = "\\t\\n\\f\\r "
# POSIX classes Go's regexp accepts in brackets, as Python class ranges.
_POSIX_CLASSES = {
    "alnum": "0-9A-Za-z",
    "alpha": "A-Za-z",
    "ascii": "\\x00-\\x7f",
    "blank": "\\t ",
    "cntrl": "\\x00-\\x1f\\x7f",
    "digit": "0-9",
    "graph": "!-~",
    "lower": "a-z",
    "print": " -~",
    "punct": "!-/:-@\\[-`{-~",
    "space": "\\t\\n\\v\\f\\r ",
    "upper": "A-Z",
    "word": "0-9A-Za-z_",
    "xdigit": "0-9A-Fa-f",
}


class _MatchType(Enum):
    EXACT = "exact"
    PREFIX = "prefix"
    SUFFIX = "suffix"
    REGEX = "regex"


@dataclass(frozen=True)
class _Pattern:
    cleaned: str
    exclusion: bool
    match_type: _MatchType
    regex: re.Pattern[str] | None

    def match(self, path: str) -> bool:
        if self.match_type is _MatchType.EXACT:
            return path == self.cleaned
        if self.match_type is _MatchType.PREFIX:
            return path.startswith(self.cleaned[:-2])
        if self.match_type is _MatchType.SUFFIX:
            suffix = self.cleaned[2:]
            return path.endswith(suffix) or (suffix.startswith("/") and path == suffix[1:])
        if self.regex is None:
            return False
        # Like Go's MatchString, the regexp may match anywhere; its own anchors decide.
        return self.regex.search(path) is not None

    def without_trailing_glob(self) -> str:
        return self.cleaned.removesuffix("/**").removesuffix("/*")


def _clean(pattern: str) -> str:
    """Lexically clean a pattern the way Go's ``filepath.Clean`` does."""
    cleaned = posixpath.normpath(pattern)
    # normpath keeps exactly two leading slashes, Clean folds them into one.
    return "/" + cleaned.lstrip("/") if cleaned.startswith("//") else cleaned


def _glob_chunks(pattern: str) -> Iterator[str]:
    """Split a pattern at unbracketed stars, as Go's ``filepath.Match`` scans it."""
    while pattern:
        pattern = pattern.lstrip("*")
        in_range = False
        index = 0
        while index < len(pattern):
            char = pattern[index]
            if char == "\\":
                if index + 1 < len(pattern):
                    index += 1
            elif char == "[":
                in_range = True
            elif char == "]":
                in_range = False
            elif char == "*" and not in_range:
                break
            index += 1
        yield pattern[:index]
        pattern = pattern[index:]


def _skip_glob_class_char(chunk: str, index: int) -> int:
    """Step over one bracket expression character the way Go's ``filepath.Match`` reads it."""
    if index >= len(chunk) or chunk[index] in "-]":
        raise ValueError("syntax error in pattern")
    if chunk[index] == "\\":
        index += 1
        if index >= len(chunk):
            raise ValueError("syntax error in pattern")
    index += 1
    if index >= len(chunk):
        raise ValueError("syntax error in pattern")
    return index


def _check_glob_syntax(pattern: str) -> None:
    """Reject a pattern that Go's ``filepath.Match`` reports as malformed, as Docker does."""
    for chunk in _glob_chunks(pattern):
        index = 0
        while index < len(chunk):
            char = chunk[index]
            index += 1
            if char == "[":
                if index < len(chunk) and chunk[index] == "^":
                    index += 1
                ranges = 0
                while not (index < len(chunk) and chunk[index] == "]" and ranges > 0):
                    index = _skip_glob_class_char(chunk, index)
                    if chunk[index] == "-":
                        index = _skip_glob_class_char(chunk, index + 1)
                    ranges += 1
                index += 1
            elif char == "\\":
                if index >= len(chunk):
                    raise ValueError("syntax error in pattern")
                index += 1


_CONTROL_ESCAPES = {"a": "\a", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v"}
# Go's assertions, as Python spells them. Go's \z is Python's \Z.
_ASSERTION_ESCAPES = {"A": "\\A", "b": "\\b", "B": "\\B", "z": "\\Z"}
_HEX_DIGITS = frozenset("0123456789abcdefABCDEF")
_OCTAL_DIGITS = frozenset("01234567")


def _escaped_char(regex: str, index: int) -> tuple[str, int] | None:
    """Read the character a Go regexp escape at ``regex[index]`` stands for.

    Returns ``None`` for an escape that is not a single character, such as a class or assertion.
    """
    if index + 1 >= len(regex):
        raise ValueError("trailing backslash")
    char = regex[index + 1]
    if char in _CONTROL_ESCAPES:
        return _CONTROL_ESCAPES[char], index + 2
    if char == "x":
        if regex[index + 2 : index + 3] == "{":
            end = regex.find("}", index + 3)
            digits = regex[index + 3 : end] if end != -1 else ""
            if not digits or not _HEX_DIGITS.issuperset(digits) or int(digits, 16) > 0x10FFFF:
                raise ValueError("invalid escape \\x{...}")
            return chr(int(digits, 16)), end + 1
        digits = regex[index + 2 : index + 4]
        if len(digits) != 2 or not _HEX_DIGITS.issuperset(digits):
            raise ValueError("invalid escape \\x")
        return chr(int(digits, 16)), index + 4
    if char in _OCTAL_DIGITS:
        # A single non-zero digit would be a backreference, which Go does not support.
        end = index + 2
        while end < index + 4 and regex[end : end + 1] in _OCTAL_DIGITS and regex[end : end + 1]:
            end += 1
        if char != "0" and end == index + 2:
            raise ValueError(f"invalid escape \\{char}")
        return chr(int(regex[index + 1 : end], 8)), end
    if char in _PERL_CLASS_ESCAPES or (char.isascii() and char.isalnum()):
        return None
    if not char.isascii():
        raise ValueError(f"invalid escape \\{char}")
    return char, index + 2


def _regex_class_char(regex: str, index: int) -> tuple[str, str, int]:
    """Read one literal character of a Go regexp class as a Python class fragment."""
    if regex[index] != "\\":
        return re.escape(regex[index]), regex[index], index + 1
    escaped = _escaped_char(regex, index)
    if escaped is None:
        raise ValueError(f"unsupported escape \\{regex[index + 1]} in a character class")
    char, index = escaped
    return re.escape(char), char, index


def _class_union(body: str, complements: list[str], negated: bool) -> str:
    """A class holding ``body`` plus the complement of each set in ``complements``.

    Go's ``[:^name:]`` and ``\\S`` are such complements. A Python class cannot hold a negated set, so a class
    with complements becomes an alternation, or a lookahead when ``negated``.
    """
    if not complements:
        return f"[{'^' if negated else ''}{body}]"
    if not body and len(complements) == 1:
        return f"[{complements[0]}]" if negated else f"[^{complements[0]}]"
    if not negated:
        return "(?:" + "|".join(([f"[{body}]"] if body else []) + [f"[^{c}]" for c in complements]) + ")"
    # Outside body and inside every complemented set.
    lookaheads = (f"(?![{body}])" if body else "") + "".join(f"(?=[{c}])" for c in complements)
    return f"(?:{lookaheads}[\\s\\S])"


def _translate_regex_class(regex: str, index: int) -> tuple[str, int]:
    """Translate a Go regexp bracket expression starting after its ``[``."""
    translated = ""
    complements: list[str] = []
    negated = index < len(regex) and regex[index] == "^"
    if negated:
        index += 1
    first = True
    while True:
        if index >= len(regex):
            raise ValueError("missing closing ]")
        if regex[index] == "]" and not first:
            return _class_union(translated, complements, negated), index + 1
        first = False
        if regex.startswith("[:", index) and (end := regex.find(":]", index + 2)) != -1:
            name = regex[index + 2 : end]
            class_name = name.removeprefix("^")
            if class_name not in _POSIX_CLASSES:
                raise ValueError(f"unsupported character class [:{name}:]")
            if name.startswith("^"):
                complements.append(_POSIX_CLASSES[class_name])
            else:
                translated += _POSIX_CLASSES[class_name]
            index = end + 2
            continue
        if regex[index] == "\\" and regex[index + 1 : index + 2] in _PERL_CLASS_ESCAPES:
            escape = regex[index + 1]
            if escape == "S":
                complements.append(_GO_SPACE)
            else:
                translated += _GO_SPACE if escape == "s" else regex[index : index + 2]
            index += 2
            continue
        low_fragment, low, index = _regex_class_char(regex, index)
        if index + 1 < len(regex) and regex[index] == "-" and regex[index + 1] != "]":
            high_fragment, high, index = _regex_class_char(regex, index + 1)
            if high < low:
                raise ValueError("invalid character class range")
            translated += f"{low_fragment}-{high_fragment}"
        else:
            translated += low_fragment


def _translate_escape(regex: str, index: int) -> tuple[str, int]:
    """Translate a Go regexp escape outside a character class."""
    escaped = _escaped_char(regex, index)
    if escaped is not None:
        char, index = escaped
        return re.escape(char), index
    char = regex[index + 1]
    if char == "s":
        return f"[{_GO_SPACE}]", index + 2
    if char == "S":
        return f"[^{_GO_SPACE}]", index + 2
    if char in _PERL_CLASS_ESCAPES:
        return regex[index : index + 2], index + 2
    if char in _ASSERTION_ESCAPES:
        return _ASSERTION_ESCAPES[char], index + 2
    if char == "Q":
        # Everything up to \E, or the end, is literal text.
        end = regex.find("\\E", index + 2)
        literal = regex[index + 2 :] if end == -1 else regex[index + 2 : end]
        return re.escape(literal), len(regex) if end == -1 else end + 2
    # Unicode classes (\p, \P) have no equivalent in Python's re module.
    raise ValueError(f"unsupported escape \\{char}")


def _translate_regex(regex: str) -> str:
    """Translate the Go regexp Docker builds for a pattern into the Python equivalent."""
    translated = ""
    index = 0
    while index < len(regex):
        char = regex[index]
        if char == "[":
            fragment, index = _translate_regex_class(regex, index + 1)
            translated += fragment
        elif char == "\\":
            fragment, index = _translate_escape(regex, index)
            translated += fragment
        elif char == "{":
            repeat = _REPEAT.match(regex, index)
            if repeat is None:
                translated += "\\{"
                index += 1
                continue
            low = int(repeat.group(1))
            high = None if not repeat.group(3) else int(repeat.group(3))
            if low > _MAX_REPEAT or (high is not None and (high > _MAX_REPEAT or high < low)):
                raise ValueError(f"invalid repeat count {repeat.group(0)}")
            translated += repeat.group(0)
            index = repeat.end()
        elif char == "$":
            # Go's "$" only matches at the very end, Python's also before a final newline.
            translated += "\\Z"
            index += 1
        else:
            translated += char
            index += 1
    return translated


def _compile(cleaned: str, exclusion: bool) -> _Pattern:
    """Translate one pattern into a matcher, raising ``ValueError`` if Docker would reject it."""
    _check_glob_syntax(cleaned)
    regex = "^"
    match_type = _MatchType.EXACT
    position = 0
    index = 0
    while position < len(cleaned):
        char = cleaned[position]
        position += 1
        if char == "*":
            if position < len(cleaned) and cleaned[position] == "*":
                position += 1
                # "**/" behaves like "**".
                if position < len(cleaned) and cleaned[position] == "/":
                    position += 1
                if position == len(cleaned):
                    if match_type is _MatchType.EXACT:
                        match_type = _MatchType.PREFIX
                    else:
                        regex += ".*"
                        match_type = _MatchType.REGEX
                else:
                    regex += "(.*/)?"
                    match_type = _MatchType.REGEX
                if index == 0:
                    match_type = _MatchType.SUFFIX
            else:
                regex += "[^/]*"
                match_type = _MatchType.REGEX
        elif char == "?":
            regex += "[^/]"
            match_type = _MatchType.REGEX
        elif char in _LITERAL_REGEX_CHARS:
            regex += "\\" + char
        elif char == "\\":
            if position < len(cleaned):
                regex += "\\" + cleaned[position]
                position += 1
                match_type = _MatchType.REGEX
            else:
                regex += "\\"
        elif char in "[]":
            regex += char
            match_type = _MatchType.REGEX
        else:
            regex += char
        index += 1

    if match_type is not _MatchType.REGEX:
        return _Pattern(cleaned, exclusion, match_type, None)
    # Docker's regexp is a Go one. Translate it so that it matches the same paths in Python.
    try:
        compiled = re.compile(_translate_regex(regex + "$"), re.ASCII)
    except re.error as error:
        raise ValueError(str(error)) from error
    return _Pattern(cleaned, exclusion, match_type, compiled)


def _parse(content: str, source: str) -> list[_Pattern]:
    """Parse ``.dockerignore`` content into patterns, in file order.

    Raises:
        DaytonaValidationError: If a line holds a pattern Docker rejects.
    """
    patterns: list[_Pattern] = []
    for line_number, raw_line in enumerate(content.split("\n")):
        line = raw_line.removesuffix("\r")
        if line_number == 0:
            line = line.removeprefix("\ufeff")
        if line.startswith("#"):
            continue
        line = line.strip()
        if not line:
            continue
        if os.sep == "\\":
            # On Windows a backslash is a path separator, never an escape.
            line = line.replace("\\", "/")
        exclusion = line.startswith("!")
        if exclusion:
            line = line[1:].strip()
        if line:
            line = _clean(line)
            # A leading slash is redundant: every pattern is relative to the context root.
            if len(line) > 1 and line.startswith("/"):
                line = line[1:]
        try:
            if exclusion and not line:
                raise ValueError('illegal exclusion pattern: "!"')
            patterns.append(_compile(line, exclusion))
        except ValueError as error:
            raise DaytonaValidationError(
                f"{source}:{line_number + 1}: invalid pattern {raw_line.strip()!r}: {error}"
            ) from error
    return patterns


@dataclass(frozen=True)
class DockerIgnore:
    """The ``.dockerignore`` rules of one build context."""

    context_root: str
    patterns: tuple[_Pattern, ...]
    _has_exclusions: bool = field(init=False)
    _only_prefix_exclusions: bool = field(init=False)
    _real_context_root: str = field(init=False)

    def __post_init__(self) -> None:
        object.__setattr__(self, "_real_context_root", os.path.realpath(self.context_root))
        exclusions = [pattern for pattern in self.patterns if pattern.exclusion]
        object.__setattr__(self, "_has_exclusions", bool(exclusions))
        object.__setattr__(
            self,
            "_only_prefix_exclusions",
            not any(_WILDCARD_CHARS.intersection(pattern.without_trailing_glob()) for pattern in exclusions),
        )

    @classmethod
    def load(cls, dockerignore_path: str | None) -> DockerIgnore | None:
        """Read the rules at ``dockerignore_path``.

        Returns ``None`` when there is no such file or it has no rules, so that callers can keep
        the unfiltered behaviour for contexts without a ``.dockerignore``.

        Raises:
            DaytonaValidationError: If the file holds a pattern Docker rejects.
        """
        if dockerignore_path is None or not os.path.isfile(dockerignore_path):
            return None
        with open(dockerignore_path, encoding="utf-8", errors="surrogateescape") as dockerignore_file:
            patterns = _parse(dockerignore_file.read(), dockerignore_path)
        if not patterns:
            return None
        return cls(os.path.dirname(os.path.abspath(dockerignore_path)), tuple(patterns))

    def relative(self, path: str) -> str | None:
        """Return ``path`` relative to the context root, or ``None`` if it lies outside it.

        Links in the parent directories of ``path`` are resolved first and the result is taken
        against the resolved context root, so a path that reaches a file through a linked
        directory gets the name the file has in the context. The last element is not resolved: a
        link is named by itself.
        """
        absolute = os.path.abspath(path)
        if absolute == self.context_root:
            return "."
        parent, name = os.path.split(absolute)
        return _relative_to(os.path.join(os.path.realpath(parent), name), self._real_context_root)

    def relatives(self, path: str) -> tuple[str, ...]:
        """Every name ``path`` has in the context: the one :meth:`relative` returns and the one
        it is written with. A source is left out when the rules exclude either name, since Docker
        sends it under neither. Empty when ``path`` lies outside the context.
        """
        names = (self.relative(path), _relative_to(os.path.abspath(path), self.context_root))
        return tuple(dict.fromkeys(name for name in names if name is not None))

    def match(self, relative: str, parent: tuple[bool, ...] | None) -> tuple[bool, tuple[bool, ...]]:
        """Match a context-relative path the way BuildKit does while it walks the context.

        ``parent`` holds, per pattern, whether it matched the parent directory (``None`` for an
        entry at the context root). Returns whether the path is excluded and the per-pattern results
        to pass on to its children. A pattern that matched a parent applies to every entry below
        it, and one skipped at the parent is checked against the entry itself only.
        """
        excluded = False
        results: list[bool] = []
        for index, pattern in enumerate(self.patterns):
            matched = parent is not None and parent[index]
            if not matched:
                # An exclusion can only change an excluded path, an inclusion an included one.
                if pattern.exclusion != excluded:
                    results.append(False)
                    continue
                matched = pattern.match(relative)
            results.append(matched)
            if matched:
                excluded = not pattern.exclusion
        return excluded, tuple(results)

    def excludes(self, relative: str) -> bool:
        """Whether a context-relative path is excluded, given the directories above it."""
        if relative == ".":
            # Docker never excludes the context root itself.
            return False
        parts = relative.split("/")
        parent = None
        for depth in range(1, len(parts)):
            _, parent = self.match("/".join(parts[:depth]), parent)
        return self.match(relative, parent)[0]

    def may_include_below(self, relative_dir: str) -> bool:
        """Whether a later ``!`` rule could re-include something inside an excluded directory."""
        if not self._has_exclusions:
            return False
        if not self._only_prefix_exclusions:
            return True
        dir_slash = relative_dir + "/"
        return any(
            (pattern.without_trailing_glob() + "/").startswith(dir_slash)
            for pattern in self.patterns
            if pattern.exclusion
        )


def _relative_to(absolute: str, root: str) -> str | None:
    try:
        relative = os.path.relpath(absolute, root)
    except ValueError:  # a different drive on Windows
        relative = ".."
    relative = relative.replace(os.sep, "/")
    if relative == ".." or relative.startswith("../"):
        # On a case-insensitive file system the two can name the same directory in different
        # cases, for example through a link whose target spells the context in another case.
        found = _relative_by_same_file(absolute, root)
        if found is None:
            return None
        relative = found
    return _on_disk_relative(root, relative)


def is_within_by_same_file(path: str, root: str) -> bool:
    """Whether ``root``, or a directory that is the same file, is ``path`` or one of its parents.
    On a case-insensitive file system the two can spell the same directory in different cases."""
    return _relative_by_same_file(path, root) is not None


_WINDOWS = os.name == "nt"
# File IDs Windows reports for a file it cannot name by one: all ones in 64 and in 128 bits.
_WINDOWS_NO_FILE_ID = (2**64 - 1, 2**128 - 1)


def _is_known_file_id(file_id: int, windows: bool) -> bool:
    """Whether an inode number or Windows file ID names a single file. A file system without them
    reports 0, and Windows reports all ones for a file whose ID it cannot give."""
    return file_id != 0 and not (windows and file_id in _WINDOWS_NO_FILE_ID)


def _same_file(first: str, second: str, follow: bool = True) -> bool:
    """Whether two paths are the same file. Their device and inode decide when both name a single
    file; otherwise the paths are compared with every link resolved, and two entries of which one
    is a link, compared without following it, are never the same."""
    stat_of = os.stat if follow else os.lstat
    try:
        first_stat, second_stat = stat_of(first), stat_of(second)
    except OSError:
        return False
    if _is_known_file_id(first_stat.st_ino, _WINDOWS) and _is_known_file_id(second_stat.st_ino, _WINDOWS):
        return (first_stat.st_dev, first_stat.st_ino) == (second_stat.st_dev, second_stat.st_ino)
    if not follow and (stat.S_ISLNK(first_stat.st_mode) or stat.S_ISLNK(second_stat.st_mode)):
        return False
    return os.path.realpath(first) == os.path.realpath(second)


def _may_be_same_entry(path: str, other: str, same_case: bool) -> bool:
    """Whether the entry ``other`` may be the one ``path`` opens, for finding the name a directory
    lists. Links are compared, not followed. Without usable file IDs on both, two entries whose
    names differ only in case count as the same: a name that opens an entry but is not listed can
    only be such an alias. Any other pair is compared as :func:`_same_file` does."""
    try:
        first_stat, second_stat = os.lstat(path), os.lstat(other)
    except OSError:
        return False
    if _is_known_file_id(first_stat.st_ino, _WINDOWS) and _is_known_file_id(second_stat.st_ino, _WINDOWS):
        return (first_stat.st_dev, first_stat.st_ino) == (second_stat.st_dev, second_stat.st_ino)
    return same_case or _same_file(path, other, follow=False)


def _relative_by_same_file(absolute: str, root: str) -> str | None:
    """Find ``root`` among ``absolute`` and its parent directories by file identity, and return
    ``absolute`` relative to it. ``absolute`` itself is not followed if it is a link."""
    if not os.path.isdir(root):
        return None
    if not os.path.islink(absolute) and _same_file(absolute, root):
        return "."
    directory = os.path.dirname(absolute)
    while True:
        if _same_file(directory, root):
            try:
                return os.path.relpath(absolute, directory).replace(os.sep, "/")
            except ValueError:
                return None
        parent = os.path.dirname(directory)
        if parent == directory:
            return None
        directory = parent


def _on_disk_relative(root: str, relative: str) -> str:
    """Spell each element of ``relative`` as its directory lists it.

    On a case-insensitive file system a path written in another case opens the same file, and the
    rules must see the name Docker's walk would. An element that does not exist is left as written.
    """
    if relative == ".":
        return relative
    parts = relative.split("/")
    current = root
    for index, part in enumerate(parts):
        parts[index] = _listed_name(current, part)
        current = os.path.join(current, parts[index])
    return "/".join(parts)


def _listed_name(directory: str, name: str) -> str:
    """The name ``directory`` lists for its entry ``name``: ``name`` itself when it is listed, else
    the listed entry that is the same file (another case, a Windows short name or another Unicode
    form), else ``name``. Links are compared, not followed."""
    path = os.path.join(directory, name)
    if not os.path.lexists(path) or not _may_be_alias(directory, name):
        return name
    try:
        entries = os.listdir(directory)
    except OSError:
        return name
    if name in entries:
        return name
    folded = name.casefold()
    for entry in sorted(entries, key=lambda entry: entry.casefold() != folded):
        if _may_be_same_entry(path, os.path.join(directory, entry), entry.casefold() == folded):
            return entry
    return name


def _may_be_alias(directory: str, name: str) -> bool:
    """Whether ``name`` may open an entry ``directory`` lists under another name. That needs a
    case-insensitive file system, a Windows short name (which holds a ``~``) or a non-ASCII name;
    an ASCII name whose other case is not the same entry is the listed name."""
    if not name.isascii() or "~" in name:
        return True
    if _WINDOWS and name.endswith((".", " ")):
        # Windows drops a trailing dot or space when it opens a name.
        return True
    swapped = name.swapcase()
    if swapped == name:
        return False
    return _may_be_same_entry(os.path.join(directory, name), os.path.join(directory, swapped), same_case=True)


# The context-relative name of an entry and, per pattern, whether it matched the entry's parent
# directory (None at the context root).
_View = tuple[str, tuple[bool, ...] | None]


@dataclass
class _PendingDir:
    """An excluded directory that is archived only if something below it is re-included."""

    local_path: str
    archive_path: str
    emitted: bool = False


_FILE_ATTRIBUTE_REPARSE_POINT = 0x400
# The name-surrogate bit of a Windows reparse tag (IsReparseTagNameSurrogate): the entry stands
# for another path, as a symbolic link or a directory junction does.
_NAME_SURROGATE = 0x20000000
# Only Windows stat results carry reparse attributes; elsewhere the walks skip the lstat each
# entry would otherwise cost.
_REPARSE_POINTS = hasattr(os.stat_result, "st_reparse_tag")


def stands_for_other_path(metadata: os.stat_result) -> bool:
    """Whether an ``os.lstat`` result is a Windows reparse point that stands for another path
    without being a symbolic link: a directory junction, for one.

    CPython reports only symbolic links as links; a junction reads as a directory (and other
    name-surrogate reparse points as directories or files), so a walk would list and read its
    target. Stat results elsewhere carry no reparse attributes, so this is always false there.
    """
    if stat.S_ISLNK(metadata.st_mode):
        return False
    attributes: int = getattr(metadata, "st_file_attributes", 0)
    tag: int = getattr(metadata, "st_reparse_tag", 0)
    return bool(attributes & _FILE_ATTRIBUTE_REPARSE_POINT) and bool(tag & _NAME_SURROGATE)


def walk_source_tree(path: str) -> Iterator[tuple[str, list[str], list[str]]]:
    """``os.walk`` of a source directory without the entries that stand for another path.

    Such an entry is neither listed nor read, as it is left out of the archive. ``path`` itself
    is walked even when it is one: following the declared source is intended.
    """
    for root, dirs, files in os.walk(path):
        if _REPARSE_POINTS:
            dirs[:] = [name for name in dirs if not _stands_for_other_path_at(os.path.join(root, name))]
            files[:] = [name for name in files if not _stands_for_other_path_at(os.path.join(root, name))]
        yield root, dirs, files


def _stands_for_other_path_at(path: str) -> bool:
    try:
        return stands_for_other_path(os.lstat(path))
    except OSError:
        # Gone since it was listed: reading it fails as it did before.
        return False


def _walk(
    local_path: str,
    archive_path: str,
    views: tuple[_View, ...],
    dockerignore: DockerIgnore | None,
    pending: list[_PendingDir],
    root: bool = False,
) -> Iterator[tuple[str, str]]:
    metadata = os.lstat(local_path)
    # An entry that stands for another path (a Windows directory junction) is left out: archiving
    # it would read its target, which can lie outside the source. Symbolic links stay links.
    if not root and stands_for_other_path(metadata):
        return
    is_dir = stat.S_ISDIR(metadata.st_mode)
    # An entry is kept only when the rules keep it under each of its names.
    excluded = False
    may_include_below = True
    child_views: list[_View] = []
    for relative, parent in views:
        if relative == ".":
            child_views.append((relative, None))
            continue
        assert dockerignore is not None
        view_excluded, results = dockerignore.match(relative, parent)
        child_views.append((relative, results))
        if view_excluded:
            excluded = True
            may_include_below = may_include_below and dockerignore.may_include_below(relative)
    if excluded:
        if not is_dir or not may_include_below:
            return
        pending = [*pending, _PendingDir(local_path, archive_path)]
    else:
        for directory in pending:
            if not directory.emitted:
                directory.emitted = True
                yield directory.local_path, directory.archive_path
        pending = []
        yield local_path, archive_path

    if not is_dir:
        return
    # Same order as tarfile's own recursive add, so an archive that excludes nothing is unchanged.
    for name in sorted(os.listdir(local_path)):
        yield from _walk(
            os.path.join(local_path, name),
            posixpath.join(archive_path, name),
            tuple((name if relative == "." else f"{relative}/{name}", results) for relative, results in child_views),
            dockerignore,
            pending,
        )


def iter_context_entries(
    source_path: str, archive_base_path: str, dockerignore: DockerIgnore | None
) -> Iterator[tuple[str, str]]:
    """Yield ``(local path, archive path)`` for every entry of a source that the rules keep.

    Entries come in the order ``tarfile`` adds them. Symlinks are kept as links and never
    followed, an entry that stands for another path (a Windows directory junction) is left out,
    and a source outside the context root, or without rules, is not filtered at all. A source
    reached through a linked directory is matched by the name of what it reaches as well as by
    its own (see :meth:`DockerIgnore.relatives`), and left out when either is excluded, as a
    directory walk leaves out an excluded entry.
    """
    views: list[_View] = []
    for relative in dockerignore.relatives(source_path) if dockerignore is not None else ():
        assert dockerignore is not None
        parent = None
        if relative != ".":
            # Match the directories above the source as BuildKit's walk from the context root would.
            parts = relative.split("/")
            for depth in range(1, len(parts)):
                ancestor = "/".join(parts[:depth])
                excluded, parent = dockerignore.match(ancestor, parent)
                if excluded and not dockerignore.may_include_below(ancestor):
                    return
        views.append((relative, parent))
    yield from _walk(source_path, archive_base_path, tuple(views), dockerignore, [], root=True)


def add_context_to_tar(
    tar: tarfile.TarFile, source_path: str, archive_base_path: str, dockerignore: DockerIgnore | None
) -> None:
    """Add the entries of a source that the rules keep to ``tar``."""
    if dockerignore is None and not _REPARSE_POINTS:
        # No rules, and no reparse points to leave out off Windows: tarfile's recursive add
        # archives the same entries in the same order.
        tar.add(source_path, arcname=archive_base_path)
        return
    for local_path, archive_path in iter_context_entries(source_path, archive_base_path, dockerignore):
        tar.add(local_path, arcname=archive_path, recursive=False)


def hash_context_entries(
    update: Callable[[bytes], None], source_path: str, archive_base_path: str, dockerignore: DockerIgnore | None
) -> None:
    """Feed exactly the entries `add_context_to_tar` archives into a hash's ``update``."""
    for local_path, archive_path in iter_context_entries(source_path, archive_base_path, dockerignore):
        name = os.fsencode(archive_path)
        if os.path.islink(local_path):
            update(b"l\0" + name + b"\0" + os.fsencode(os.readlink(local_path)) + b"\0")
        elif os.path.isdir(local_path):
            update(b"d\0" + name + b"\0")
        else:
            update(b"f\0" + name + b"\0" + str(os.path.getsize(local_path)).encode() + b"\0")
            with open(local_path, "rb") as file:
                while chunk := file.read(8192):
                    update(chunk)
