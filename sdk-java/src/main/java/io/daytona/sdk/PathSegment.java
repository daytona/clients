// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaBadRequestException;

import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;

/**
 * Encodes ids for hand-built toolbox URLs as exactly one path segment.
 */
final class PathSegment {
    private PathSegment() {
    }

    /**
     * Percent-encodes {@code value} as one path segment: {@code /}, {@code ?}, {@code #},
     * {@code %} and every other reserved character are encoded, so the id cannot add segments,
     * a query or a fragment.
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
        if (value.isBlank()) {
            throw new DaytonaBadRequestException(name + " must be a non-empty string");
        }
        if (value.equals(".") || value.equals("..")) {
            throw new DaytonaBadRequestException(name + " must not be '.' or '..'");
        }
        if (hasLoneSurrogate(value)) {
            throw new DaytonaBadRequestException(name + " must not contain a surrogate code point");
        }
        return URLEncoder.encode(value, StandardCharsets.UTF_8).replace("+", "%20");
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
