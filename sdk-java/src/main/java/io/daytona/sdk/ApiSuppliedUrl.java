// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaException;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import okhttp3.Request;

import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.function.Supplier;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/** Rules for URLs the API returns that the SDK then sends the caller's credential to. */
final class ApiSuppliedUrl {

    /** The message of a toolbox URL from the API that the SDK refuses; it names neither the URL nor a credential. */
    static final String REFUSED_TOOLBOX_URL_MESSAGE =
            "The toolbox URL the API returned for this sandbox is not a usable https URL; "
                    + "plain http is accepted only for a loopback host or when the client's API URL uses http";

    /** The message of a build logs URL from the API that the SDK refuses; it names neither the URL nor a credential. */
    static final String REFUSED_BUILD_LOGS_URL_MESSAGE =
            "The build logs URL the API returned is not a usable https URL; "
                    + "plain http is accepted only for a loopback host or when the client's API URL uses http";

    /** The message of an analytics API URL from the API that the SDK refuses; it names neither the URL nor a credential. */
    static final String REFUSED_ANALYTICS_URL_MESSAGE =
            "The analytics API URL the API returned is not a usable https URL; "
                    + "plain http is accepted only for a loopback host or when the client's API URL uses http";

    /** The message of a credentialed request answered with a redirect. */
    static final String REDIRECT_NOT_FOLLOWED_MESSAGE =
            "The server answered with a redirect, which the SDK does not follow";

    /** Hosts a plain {@code http} URL from the API may name, as written (case aside). */
    private static final Set<String> LOOPBACK_HOSTS =
            new HashSet<String>(Arrays.asList("localhost", "127.0.0.1", "[::1]"));
    private static final Pattern AUTHORITY = Pattern.compile("^([A-Za-z][A-Za-z0-9+.-]*)://([^/?#]*)");

    private ApiSuppliedUrl() {
    }

    /**
     * Whether the SDK may send the caller's credential to {@code url}, a URL the API returned
     * (a toolbox proxy URL, a build logs URL, the analytics API URL), checked exactly as given:
     * no ASCII control character, no backslash, no leading or trailing space, a host, and
     * {@code https}, or plain {@code http} to a loopback host ({@code localhost},
     * {@code 127.0.0.1}, {@code [::1]}, as written, case aside) or when the client's own API URL
     * {@code apiUrl} is plain {@code http}. The TypeScript, Python, Ruby and Go SDKs apply the
     * same rule.
     */
    static boolean allowed(String url, String apiUrl) {
        if (url == null || url.startsWith(" ") || url.endsWith(" ") || url.indexOf('\\') >= 0
                || hasControlCharacter(url)) {
            return false;
        }
        Matcher authority = AUTHORITY.matcher(url);
        if (!authority.find()) {
            return false;
        }
        String host = writtenHost(authority.group(2));
        if (host.isEmpty() || "[]".equals(host)) {
            return false;
        }
        // OkHttp sends the request, so it must read the URL too.
        HttpUrl parsed = HttpUrl.parse(url);
        if (parsed == null) {
            return false;
        }
        String scheme = authority.group(1).toLowerCase(Locale.ROOT);
        if ("https".equals(scheme)) {
            return true;
        }
        if (!"http".equals(scheme)) {
            return false;
        }
        // The parsed host must agree, so userinfo cannot make another host look like one.
        String parsedHost = parsed.host().contains(":") ? "[" + parsed.host() + "]" : parsed.host();
        if (LOOPBACK_HOSTS.contains(host) && LOOPBACK_HOSTS.contains(parsedHost.toLowerCase(Locale.ROOT))) {
            return true;
        }
        return apiUrl != null && apiUrl.regionMatches(true, 0, "http:", 0, 5);
    }

    /** The host of an authority as written, after any userinfo (brackets kept, lowercased). */
    private static String writtenHost(String authority) {
        String hostPort = authority.substring(authority.lastIndexOf('@') + 1);
        String host;
        if (hostPort.startsWith("[")) {
            int end = hostPort.indexOf(']');
            host = end < 0 ? hostPort : hostPort.substring(0, end + 1);
        } else {
            int colon = hostPort.indexOf(':');
            host = colon < 0 ? hostPort : hostPort.substring(0, colon);
        }
        return host.toLowerCase(Locale.ROOT);
    }

    private static boolean hasControlCharacter(String value) {
        for (int i = 0; i < value.length(); i++) {
            char c = value.charAt(i);
            if (c < 0x20 || c == 0x7f) {
                return true;
            }
        }
        return false;
    }

    /**
     * The follow URL of a build log stream the API returned.
     *
     * @throws DaytonaException if the URL may not be used; the error names no URL. When the logs
     *         are a sandbox's, the sandbox exists by then, so the error names it.
     */
    static String buildLogsFollowUrl(String url, String apiUrl, String sandboxId) {
        if (!allowed(url, apiUrl)) {
            String created = sandboxId == null || sandboxId.isEmpty() ? ""
                    : " Sandbox " + sandboxId + " was created; use daytona.get(\"" + sandboxId
                            + "\") to check on it, and pass the returned Sandbox to daytona.delete() to remove it.";
            throw new DaytonaException(REFUSED_BUILD_LOGS_URL_MESSAGE + created);
        }
        // The query goes before any fragment, which is never sent.
        int fragment = url.indexOf('#');
        String beforeFragment = fragment < 0 ? url : url.substring(0, fragment);
        String afterFragment = fragment < 0 ? "" : url.substring(fragment);
        return beforeFragment + (beforeFragment.contains("?") ? "&" : "?") + "follow=true" + afterFragment;
    }

    /** A copy of {@code client} that follows no redirect: every SDK request carries the caller's credential. */
    static OkHttpClient noRedirects(OkHttpClient client) {
        if (!client.followRedirects() && !client.followSslRedirects()) {
            return client;
        }
        return client.newBuilder().followRedirects(false).followSslRedirects(false).build();
    }

    /** The error for a credentialed request answered with redirect {@code status}. */
    static DaytonaException redirectNotFollowed(int status) {
        return new DaytonaException(status, REDIRECT_NOT_FOLLOWED_MESSAGE + " (HTTP " + status + ")");
    }

    /**
     * The message of a websocket handshake answered with a redirect, or {@code fallback} for any
     * other failure.
     */
    static String websocketFailureMessage(okhttp3.Response response, String fallback) {
        int status = websocketRedirectStatus(response);
        return status != 0 ? REDIRECT_NOT_FOLLOWED_MESSAGE + " (HTTP " + status + ")" : fallback;
    }

    /** The status of a websocket handshake answered with a redirect, or 0 for any other failure. */
    static int websocketRedirectStatus(okhttp3.Response response) {
        return response != null && response.code() >= 300 && response.code() < 400 ? response.code() : 0;
    }

    /**
     * A toolbox API client that refuses every request, before anything is sent, while the toolbox
     * URL of its sandbox may not be used. The sandbox's metadata stays usable, and a later refresh
     * that returns a usable URL makes the client usable again.
     */
    static final class ToolboxApiClient extends io.daytona.toolbox.client.ApiClient {
        private final Supplier<String> toolboxProxyUrl;
        private final String apiUrl;

        ToolboxApiClient(Supplier<String> toolboxProxyUrl, String apiUrl) {
            super();
            this.toolboxProxyUrl = toolboxProxyUrl;
            this.apiUrl = apiUrl;
            setHttpClient(noRedirects(getHttpClient()));
        }

        /**
         * The base path requests are built from, read once, after both it and the sandbox's toolbox
         * URL pass the rule, so a refresh that changes the path meanwhile cannot redirect the request.
         *
         * @throws DaytonaException when the toolbox URL may not be used; the error names no URL
         */
        private String allowedBasePath() {
            return allowedBase(super.getBasePath());
        }

        private String allowedBase(String base) {
            if (!allowed(toolboxProxyUrl.get(), apiUrl) || !allowed(base, apiUrl)) {
                throw new DaytonaException(REFUSED_TOOLBOX_URL_MESSAGE);
            }
            return base;
        }

        @Override
        public String getBasePath() {
            return allowedBasePath();
        }

        @Override
        public Request buildRequest(String baseUrl, String path, String method,
                                    List<io.daytona.toolbox.client.Pair> queryParams,
                                    List<io.daytona.toolbox.client.Pair> collectionQueryParams, Object body,
                                    Map<String, String> headerParams, Map<String, String> cookieParams,
                                    Map<String, Object> formParams, String[] authNames,
                                    io.daytona.toolbox.client.ApiCallback callback)
                throws io.daytona.toolbox.client.ApiException {
            // The generated client reads the base path for each part of the request it builds; one
            // checked copy passed as the base URL makes every part use the URL that was checked.
            String requestBase = baseUrl != null ? allowedBase(baseUrl) : allowedBasePath();
            return super.buildRequest(requestBase, path, method, queryParams, collectionQueryParams, body, headerParams,
                    cookieParams, formParams, authNames, callback);
        }

        @Override
        public io.daytona.toolbox.client.ApiClient setHttpClient(OkHttpClient newHttpClient) {
            return super.setHttpClient(noRedirects(newHttpClient));
        }
    }
}
