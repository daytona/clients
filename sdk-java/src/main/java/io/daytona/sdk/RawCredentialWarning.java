// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import java.util.Map;
import java.util.logging.Logger;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

final class RawCredentialWarning {
    private static final Logger LOG = Logger.getLogger(RawCredentialWarning.class.getName());
    private static final String MESSAGE =
            "A sandbox environment variable may contain a raw API key, token, password, or other secret. "
            + "Raw environment values are readable by sandbox code and may be persisted. "
            + "Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; "
            + "otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. "
            + "https://www.daytona.io/docs/en/secrets/";

    private static final Pattern CREDENTIAL_NAME = Pattern.compile(
            "(?:^|[^A-Za-z0-9])(?:KEY|SECRET|TOKEN|PASSWORD|PASSWD|PASSPHRASE|PASS|PWD"
                    + "|CREDENTIALS?|AUTH|AUTHORIZATION|COOKIE)(?:$|[^A-Za-z0-9])"
                    + "|(?:APIKEY|ACCESSKEY|SECRETKEY|PRIVATEKEY|SIGNINGKEY|ENCRYPTIONKEY|MASTERKEY"
                    + "|SSHKEY|PASSWORD|PASSWD|PASSPHRASE|SECRET|TOKEN|CREDENTIALS?|AUTH|AUTHORIZATION)\\z",
            Pattern.CASE_INSENSITIVE);
    private static final Pattern METADATA_NAME = Pattern.compile(
            "[^A-Za-z0-9](?:ID|NAME|TYPE|METHOD|SCHEME|TTL|PATH|FILE|FILENAME|DIR|DIRECTORY"
                    + "|URL|URI|ENDPOINT|HOST|DOMAIN|PORT|COUNT|LENGTH|SIZE|LIMIT|ENABLED|DISABLED"
                    + "|REQUIRED|PRESENT|EXISTS|FORMAT|ALGORITHM|VERSION|EXPIRY|EXPIRES|DURATION"
                    + "|TIMEOUT|PREFIX|SUFFIX|REF|REFERENCE|ARN|POLICY|SECURE|HTTPONLY|SAMESITE)\\z",
            Pattern.CASE_INSENSITIVE);
    private static final Pattern PUBLIC_NAME = Pattern.compile(
            "(?:PUBLIC|PUBLISHABLE)[^A-Za-z0-9]*KEY\\z", Pattern.CASE_INSENSITIVE);
    private static final Pattern TOKEN = Pattern.compile(
            "(?:sk-|ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|glpat-|npm_|sk_live_|sk_test_"
                    + "|rk_live_|rk_test_|xoxb-|xoxp-|xoxa-|xoxr-|xoxs-|xapp-|AIza|ya29\\.)"
                    + "[A-Za-z0-9_.-]{20,}"
                    + "|(?:AKIA|ASIA)[A-Z0-9]{16}"
                    + "|(?:dtn_|dtno_|dtnv_)(?:[0-9a-f]{32}|[0-9a-f]{64})"
                    + "|dtni_[A-Za-z0-9_-]{43}"
                    + "|eyJ[A-Za-z0-9_-]{5,}\\.[A-Za-z0-9_-]{8,}\\.[A-Za-z0-9_-]{8,}");
    private static final Pattern URL_SCHEME = Pattern.compile("[A-Za-z][A-Za-z0-9+.-]*://");
    private static final Pattern URL_SIGNATURE = Pattern.compile(
            "(?:^|[^A-Za-z0-9])(?:SIG|SIGNATURE)(?:$|[^A-Za-z0-9])", Pattern.CASE_INSENSITIVE);
    private static final String[][] PRIVATE_KEY_FRAMES = privateKeyFrames();

    private RawCredentialWarning() {
    }

    static void warnIfPresent(Map<String, String> env) {
        if (env == null) {
            return;
        }
        for (Map.Entry<String, String> entry : env.entrySet()) {
            String value = entry.getValue();
            if (value == null) {
                continue;
            }
            value = value.trim();
            if (isExempt(value, 0, value.length())) {
                continue;
            }
            if (isRawCredential(entry.getKey(), value)) {
                LOG.warning(MESSAGE);
                return;
            }
        }
    }

    private static boolean isRawCredential(String name, String value) {
        if (isRecognizable(value, 0, value.length())) {
            return true;
        }
        Matcher scheme = URL_SCHEME.matcher(value);
        if (scheme.lookingAt()) {
            return hasUrlCredential(value, scheme.end());
        }
        return !isPath(value) && name != null && isCredentialName(name, 0, name.length());
    }

    private static boolean isCredentialName(String name, int start, int end) {
        return !METADATA_NAME.matcher(name).region(start, end).find()
                && !PUBLIC_NAME.matcher(name).region(start, end).find()
                && CREDENTIAL_NAME.matcher(name).region(start, end).find();
    }

    private static boolean isExempt(String value, int start, int end) {
        while (start < end && value.charAt(start) <= ' ') {
            start++;
        }
        while (end > start && value.charAt(end - 1) <= ' ') {
            end--;
        }
        return start == end || startsWith(value, start, end, "dtn_secret_")
                || startsWith(value, start, end, "dtns_") || startsWith(value, start, end, "rlps_")
                || equalsIgnoreCase(value, start, end, "test")
                || equalsIgnoreCase(value, start, end, "dummy")
                || equalsIgnoreCase(value, start, end, "placeholder")
                || equalsIgnoreCase(value, start, end, "your-api-key")
                || equalsIgnoreCase(value, start, end, "your_api_key")
                || equalsIgnoreCase(value, start, end, "changeme");
    }

    private static boolean startsWith(String value, int start, int end, String prefix) {
        return end - start >= prefix.length() && value.startsWith(prefix, start);
    }

    private static boolean equalsIgnoreCase(String value, int start, int end, String expected) {
        return end - start == expected.length()
                && value.regionMatches(true, start, expected, 0, expected.length());
    }

    private static boolean isRecognizable(String value, int start, int end) {
        return (end - start > 7 && startsWith(value, start, end, "sk-ant-"))
                || (end - start > 9 && startsWith(value, start, end, "sk-or-v1-"))
                || TOKEN.matcher(value).region(start, end).matches()
                || hasPrivateKey(value, start, end);
    }

    private static String[][] privateKeyFrames() {
        String[] labels = {"PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY", "DSA PRIVATE KEY",
                "OPENSSH PRIVATE KEY", "ENCRYPTED PRIVATE KEY", "PGP PRIVATE KEY BLOCK"};
        String[][] frames = new String[labels.length][2];
        for (int i = 0; i < labels.length; i++) {
            frames[i][0] = "-----BEGIN " + labels[i] + "-----";
            frames[i][1] = "-----END " + labels[i] + "-----";
        }
        return frames;
    }

    private static boolean hasPrivateKey(String value, int start, int end) {
        int firstBegin = indexOf(value, "-----BEGIN ", start, end);
        if (firstBegin < 0) {
            return false;
        }
        for (String[] frame : PRIVATE_KEY_FRAMES) {
            int begin = indexOf(value, frame[0], firstBegin, end);
            while (begin >= 0) {
                int contentStart = begin + frame[0].length();
                int frameEnd = indexOf(value, frame[1], contentStart, end);
                if (frameEnd < 0) {
                    break;
                }
                for (int i = contentStart; i < frameEnd; i++) {
                    if (!Character.isWhitespace(value.charAt(i))) {
                        return true;
                    }
                }
                begin = indexOf(value, frame[0], frameEnd + frame[1].length(), end);
            }
        }
        return false;
    }

    private static boolean hasUrlCredential(String value, int authorityStart) {
        int authorityEnd = authorityStart;
        while (authorityEnd < value.length()) {
            char current = value.charAt(authorityEnd);
            if (current == '/' || current == '?' || current == '#') {
                break;
            }
            authorityEnd++;
        }
        int at = value.lastIndexOf('@', authorityEnd - 1);
        if (at >= authorityStart) {
            int colon = indexOf(value, ':', authorityStart, at);
            int candidateStart = colon >= 0 ? colon + 1 : authorityStart;
            if (!isExempt(value, candidateStart, at)) {
                return true;
            }
        }

        int fragment = value.indexOf('#', authorityEnd);
        int query = value.indexOf('?', authorityEnd);
        if (query < 0 || (fragment >= 0 && query > fragment)) {
            return false;
        }
        int queryEnd = fragment >= 0 ? fragment : value.length();
        for (int componentStart = query + 1; componentStart < queryEnd;) {
            int componentEnd = indexOf(value, '&', componentStart, queryEnd);
            if (componentEnd < 0) {
                componentEnd = queryEnd;
            }
            int equals = indexOf(value, '=', componentStart, componentEnd);
            if (equals >= 0
                    && hasQueryCredential(value, componentStart, equals, componentEnd)) {
                return true;
            }
            componentStart = componentEnd + 1;
        }
        return false;
    }

    private static boolean hasQueryCredential(String value, int nameStart, int nameEnd, int end) {
        int start = nameEnd + 1;
        while (start < end && value.charAt(start) <= ' ') {
            start++;
        }
        while (end > start && value.charAt(end - 1) <= ' ') {
            end--;
        }
        return !isExempt(value, start, end)
                && (isRecognizable(value, start, end) || isCredentialName(value, nameStart, nameEnd)
                || URL_SIGNATURE.matcher(value).region(nameStart, nameEnd).find());
    }

    private static int indexOf(String value, char target, int start, int end) {
        for (int i = start; i < end; i++) {
            if (value.charAt(i) == target) {
                return i;
            }
        }
        return -1;
    }

    private static int indexOf(String value, String target, int start, int end) {
        int lastStart = end - target.length();
        for (int i = start; i <= lastStart; i++) {
            if (value.startsWith(target, i)) {
                return i;
            }
        }
        return -1;
    }

    private static boolean isPath(String value) {
        return value.startsWith("/") || value.startsWith("./") || value.startsWith("../")
                || value.startsWith("~/") || value.startsWith("\\") || value.startsWith(".\\")
                || value.startsWith("..\\") || value.startsWith("~\\") || isWindowsAbsolutePath(value);
    }

    private static boolean isWindowsAbsolutePath(String value) {
        if (value.length() < 3) {
            return false;
        }
        char drive = value.charAt(0);
        return ((drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z'))
                && value.charAt(1) == ':' && (value.charAt(2) == '/' || value.charAt(2) == '\\');
    }
}
