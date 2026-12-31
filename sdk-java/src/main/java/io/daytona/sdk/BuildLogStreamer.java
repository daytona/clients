// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaException;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.concurrent.TimeUnit;
import java.util.function.Consumer;
import java.util.function.Supplier;

class BuildLogStreamer {

    private final OkHttpClient httpClient;
    private final String authToken;
    private final String apiUrl;

    /**
     * @param apiUrl the client's own API URL; a plain http logs URL is accepted for a host other
     *               than a loopback one only when this is plain http too
     */
    BuildLogStreamer(OkHttpClient httpClient, String authToken, String apiUrl) {
        this.httpClient = httpClient.newBuilder()
                .readTimeout(5, TimeUnit.MINUTES)
                .followRedirects(false)
                .followSslRedirects(false)
                .build();
        this.authToken = authToken;
        this.apiUrl = apiUrl;
    }

    void streamLogs(String logsUrl, Consumer<String> onLog, Supplier<Boolean> isTerminal) {
        streamLogs(logsUrl, null, onLog, isTerminal);
    }

    /**
     * Streams the build logs at {@code logsUrl}, a URL the API returned for sandbox {@code sandboxId}
     * (null for a snapshot's logs).
     *
     * @throws DaytonaException if the URL may not be used (the error names no URL), or the server
     *         answers with a redirect
     */
    void streamLogs(String logsUrl, String sandboxId, Consumer<String> onLog, Supplier<Boolean> isTerminal) {
        String url = ApiSuppliedUrl.buildLogsFollowUrl(logsUrl, apiUrl, sandboxId);
        Request request = new Request.Builder()
                .url(url)
                .addHeader("Authorization", "Bearer " + authToken)
                .build();

        try (Response response = httpClient.newCall(request).execute()) {
            if (response.code() >= 300 && response.code() < 400) {
                throw ApiSuppliedUrl.redirectNotFollowed(response.code());
            }
            if (response.body() == null) return;
            BufferedReader reader = new BufferedReader(
                    new InputStreamReader(response.body().byteStream(), StandardCharsets.UTF_8));
            String line;
            while ((line = reader.readLine()) != null) {
                onLog.accept(line);
                if (isTerminal.get()) break;
            }
        } catch (java.io.IOException e) {
            if (!isTerminal.get()) {
                throw new DaytonaException("Failed to stream build logs", e);
            }
        }
    }
}
