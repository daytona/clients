// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaBadRequestException;

import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.Set;

/**
 * Encodes ids for hand-built toolbox URLs as exactly one path segment.
 */
final class PathSegment {
    private PathSegment() {
    }

    /**
     * Percent-encodes {@code value} as one path segment: every character except
     * {@code A-Z a-z 0-9 - . _ ~} is encoded ({@code /}, {@code ?}, {@code #} and {@code %}
     * included), so the id cannot add segments, a query or a fragment.
     *
     * @param value id to place in the path
     * @param name argument name used in the error message
     * @return the encoded segment
     * @throws DaytonaBadRequestException before any request if {@code value} is null, empty or
     *         whitespace only, {@code .} or {@code ..} (URL resolution would drop or collapse it),
     *         or holds an unpaired surrogate (no UTF-8 form)
     */
    static String encode(String value, String name) {
        if (value == null) {
            throw new DaytonaBadRequestException(name + " must be a string");
        }
        if (isBlank(value)) {
            throw new DaytonaBadRequestException(name + " must be a non-empty string");
        }
        if (value.equals(".") || value.equals("..")) {
            throw new DaytonaBadRequestException(name + " must not be '.' or '..'");
        }
        if (hasLoneSurrogate(value)) {
            throw new DaytonaBadRequestException(name + " must not contain a surrogate code point");
        }
        return URLEncoder.encode(value, StandardCharsets.UTF_8)
                .replace("+", "%20")
                .replace("*", "%2A")
                .replace("%7E", "~");
    }

    // Python's str.isspace() set, the whitespace rule every Daytona SDK uses for blank ids.
    private static final Set<Integer> SPACE = Set.of(
            0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x85, 0xa0, 0x1680,
            0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
            0x2028, 0x2029, 0x202f, 0x205f, 0x3000);

    private static boolean isBlank(String value) {
        return value.codePoints().allMatch(SPACE::contains);
    }

    private static boolean hasLoneSurrogate(String value) {
        for (int i = 0; i < value.length(); i++) {
            char unit = value.charAt(i);
            if (Character.isHighSurrogate(unit)) {
                if (i + 1 < value.length() && Character.isLowSurrogate(value.charAt(i + 1))) {
                    i++;
                    continue;
                }
                return true;
            }
            if (Character.isLowSurrogate(unit)) {
                return true;
            }
        }
        return false;
    }
}
