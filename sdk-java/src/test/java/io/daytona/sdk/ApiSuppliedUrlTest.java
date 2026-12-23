// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.api.client.api.SandboxApi;
import io.daytona.api.client.model.SandboxState;
import io.daytona.sdk.exception.DaytonaException;
import io.daytona.sdk.internal.EventSubscriptionManager;
import okhttp3.mockwebserver.MockResponse;
import okhttp3.mockwebserver.MockWebServer;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.function.ThrowingConsumer;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.Arguments;
import org.junit.jupiter.params.provider.MethodSource;
import org.junit.jupiter.params.provider.ValueSource;

import java.time.Duration;
import java.time.OffsetDateTime;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.TimeUnit;
import java.util.stream.Stream;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.junit.jupiter.api.Assertions.assertTimeoutPreemptively;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.verifyNoInteractions;

class ApiSuppliedUrlTest {

    private static final String HTTPS_API = "https://api.example/api";
    private static final String PUBLIC_HTTP = "http://192.0.2.1";
    private static final String KEY = "test-key";

    private MockWebServer redirecting;
    private MockWebServer elsewhere;
    private SandboxApi sandboxApi;

    @BeforeEach
    void setUp() throws Exception {
        redirecting = new MockWebServer();
        redirecting.start();
        elsewhere = new MockWebServer();
        elsewhere.start();
        sandboxApi = mock(SandboxApi.class);
    }

    @AfterEach
    void tearDown() throws Exception {
        redirecting.shutdown();
        elsewhere.shutdown();
    }

    static Stream<Arguments> urls() {
        return Stream.of(
                Arguments.of("https://proxy.app.daytona.io/toolbox", HTTPS_API, true),
                Arguments.of("HTTPS://proxy.example/toolbox", HTTPS_API, true),
                Arguments.of("https://bücher.example/toolbox", HTTPS_API, true),
                Arguments.of("https://xn--bcher-kva.example/toolbox", HTTPS_API, true),
                Arguments.of("http://bücher.example/toolbox", HTTPS_API, false),
                Arguments.of("http://127.0.0.1:4000/toolbox", HTTPS_API, true),
                Arguments.of("http://localhost:4000/toolbox", HTTPS_API, true),
                Arguments.of("http://LOCALHOST/toolbox", HTTPS_API, true),
                Arguments.of("http://[::1]:4000/toolbox", HTTPS_API, true),
                Arguments.of("http://192.0.2.1/toolbox", "http://api.internal:3000/api", true),
                Arguments.of("http://192.0.2.1/toolbox", "HTTP://api.internal", true),
                Arguments.of("http://192.0.2.1/toolbox", HTTPS_API, false),
                Arguments.of("http://192.0.2.1/toolbox", null, false),
                Arguments.of("http://127.1/toolbox", HTTPS_API, false),
                Arguments.of("http://localhost.example.com/toolbox", HTTPS_API, false),
                Arguments.of("http://127.0.0.1@192.0.2.1/toolbox", HTTPS_API, false),
                Arguments.of("http://127.0.0.2:4000\\@127.0.0.1/toolbox", HTTPS_API, false),
                Arguments.of("http://evil.example\\@127.0.0.1/toolbox", HTTPS_API, false),
                Arguments.of("https://evil.example\\@proxy.example/toolbox", HTTPS_API, false),
                Arguments.of("http://127.0.0.1:4000/tool\\box", HTTPS_API, false),
                Arguments.of("http://evil.example\\@127.0.0.1/toolbox", "http://api.internal", false),
                Arguments.of("ws://proxy.example/toolbox", HTTPS_API, false),
                Arguments.of("ftp://proxy.example/toolbox", HTTPS_API, false),
                Arguments.of(" https://proxy.example/toolbox", HTTPS_API, false),
                Arguments.of("https://proxy.example/toolbox ", HTTPS_API, false),
                Arguments.of("https://proxy.example/tool\nbox", HTTPS_API, false),
                Arguments.of("https://proxy.example/tool\tbox", HTTPS_API, false),
                Arguments.of("https://proxy.example/tool\u007fbox", HTTPS_API, false),
                Arguments.of("https:///toolbox", HTTPS_API, false),
                Arguments.of("https://user@/toolbox", HTTPS_API, false),
                Arguments.of("https://:443/toolbox", HTTPS_API, false),
                Arguments.of("http:/toolbox", "http://api.internal", false),
                Arguments.of("/toolbox", HTTPS_API, false),
                Arguments.of("", HTTPS_API, false),
                Arguments.of(null, HTTPS_API, false));
    }

    @ParameterizedTest
    @MethodSource("urls")
    void appliesTheUrlRule(String url, String apiUrl, boolean allowed) {
        assertThat(ApiSuppliedUrl.allowed(url, apiUrl)).as("%s under %s", url, apiUrl).isEqualTo(allowed);
    }

    // ---- redirects ----

    private void redirectEveryRequest(int status) {
        for (int i = 0; i < 4; i++) {
            redirecting.enqueue(new MockResponse().setResponseCode(status)
                    .setHeader("Location", elsewhere.url("/elsewhere").toString()));
            elsewhere.enqueue(new MockResponse().setResponseCode(500));
        }
    }

    private void assertNotFollowed(int status, Throwable error) {
        assertThat(error).isInstanceOf(DaytonaException.class);
        assertThat(elsewhere.getRequestCount()).as("requests sent to the redirect target").isZero();
        assertThat(redirecting.getRequestCount()).isEqualTo(1);
        assertThat(error.getMessage()).doesNotContain(KEY).doesNotContain(elsewhere.url("/").toString())
                .contains(ApiSuppliedUrl.REDIRECT_NOT_FOLLOWED_MESSAGE + " (HTTP " + status + ")");
    }

    private Sandbox sandbox(String toolboxUrl, String apiUrl, java.util.function.Supplier<String> analyticsUrl) {
        DaytonaConfig config = new DaytonaConfig.Builder().apiKey(KEY).apiUrl(apiUrl).build();
        return new Sandbox(sandboxApi, config,
                TestSupport.sandboxWithToolboxUrl("sb-1", SandboxState.STARTED, toolboxUrl),
                analyticsUrl, mock(EventSubscriptionManager.class));
    }

    static Stream<Arguments> toolboxCalls() {
        List<Arguments> calls = new ArrayList<Arguments>();
        for (int status : new int[] {302, 307}) {
            calls.add(Arguments.of(status, "generated client",
                    (ThrowingConsumer<Sandbox>) s -> s.fs.listFiles("/")));
            calls.add(Arguments.of(status, "streamed download",
                    (ThrowingConsumer<Sandbox>) s -> s.fs.downloadFileStream("/file.txt").close()));
            calls.add(Arguments.of(status, "process execution",
                    (ThrowingConsumer<Sandbox>) s -> s.process.executeCommand("id")));
            calls.add(Arguments.of(status, "websocket",
                    (ThrowingConsumer<Sandbox>) s -> s.codeInterpreter.runCode("print(1)")));
            calls.add(Arguments.of(status, "pty",
                    (ThrowingConsumer<Sandbox>) s -> s.process.connectPty("session")));
            calls.add(Arguments.of(status, "log stream",
                    (ThrowingConsumer<Sandbox>) s -> s.process.getEntrypointLogs(line -> { }, line -> { })));
        }
        return calls.stream();
    }

    @ParameterizedTest(name = "{0} {1}")
    @MethodSource("toolboxCalls")
    void toolboxRequestsFollowNoRedirect(int status, String kind, ThrowingConsumer<Sandbox> call) {
        redirectEveryRequest(status);
        Sandbox sandbox = sandbox(redirecting.url("/toolbox").toString(), HTTPS_API, () -> null);

        Throwable error = assertTimeoutPreemptively(Duration.ofSeconds(30),
                () -> org.assertj.core.api.Assertions.catchThrowable(() -> call.accept(sandbox)));

        assertNotFollowed(status, error);
        assertThat(((DaytonaException) error).getStatusCode()).isEqualTo(status);
    }

    @ParameterizedTest
    @ValueSource(ints = {302, 307})
    void apiRequestsFollowNoRedirect(int status) {
        redirectEveryRequest(status);
        DaytonaConfig config = new DaytonaConfig.Builder().apiKey(KEY)
                .apiUrl(redirecting.url("/api").toString()).build();
        try (Daytona daytona = new Daytona(config)) {
            Throwable error = org.assertj.core.api.Assertions.catchThrowable(() -> daytona.get("sb-1"));

            assertNotFollowed(status, error);
            assertThat(error).hasMessageContaining(ApiSuppliedUrl.REDIRECT_NOT_FOLLOWED_MESSAGE);
            assertThat(((DaytonaException) error).getStatusCode()).isEqualTo(status);
        }
    }

    @ParameterizedTest
    @ValueSource(ints = {302, 307})
    void buildLogRequestsFollowNoRedirect(int status) {
        redirectEveryRequest(status);
        BuildLogStreamer streamer = new BuildLogStreamer(new okhttp3.OkHttpClient(), KEY, HTTPS_API);

        Throwable error = org.assertj.core.api.Assertions.catchThrowable(() -> streamer.streamLogs(
                redirecting.url("/logs").toString(), line -> { }, () -> false));

        assertNotFollowed(status, error);
        assertThat(error).hasMessageContaining(ApiSuppliedUrl.REDIRECT_NOT_FOLLOWED_MESSAGE);
    }

    @ParameterizedTest
    @ValueSource(ints = {302, 307})
    void analyticsRequestsFollowNoRedirect(int status) {
        redirectEveryRequest(status);
        String analyticsUrl = redirecting.url("/").toString();
        Sandbox sandbox = sandbox("http://localhost:1/toolbox", HTTPS_API, () -> analyticsUrl);

        Throwable error = org.assertj.core.api.Assertions.catchThrowable(() -> sandbox.getMetrics(null, null));

        assertNotFollowed(status, error);
        assertThat(error).hasMessageContaining(ApiSuppliedUrl.REDIRECT_NOT_FOLLOWED_MESSAGE);
    }

    // ---- https rule ----

    private static void assertRefused(Throwable error, String message) {
        assertThat(error).isInstanceOf(DaytonaException.class).hasMessageContaining(message);
        assertThat(error.getMessage()).doesNotContain("192.0.2.1").doesNotContain(KEY);
    }

    static Stream<Arguments> refusedToolboxCalls() {
        return Stream.of(
                Arguments.of("generated client", (ThrowingConsumer<Sandbox>) s -> s.fs.listFiles("/")),
                Arguments.of("streamed download",
                        (ThrowingConsumer<Sandbox>) s -> s.fs.downloadFileStream("/file.txt")),
                Arguments.of("streamed upload", (ThrowingConsumer<Sandbox>) s -> s.fs.uploadFileStream(
                        new java.io.ByteArrayInputStream(new byte[] {1}), "/file.txt")),
                Arguments.of("process execution", (ThrowingConsumer<Sandbox>) s -> s.process.executeCommand("id")),
                Arguments.of("pty", (ThrowingConsumer<Sandbox>) s -> s.process.connectPty("session")),
                Arguments.of("websocket", (ThrowingConsumer<Sandbox>) s -> s.codeInterpreter.runCode("print(1)")),
                Arguments.of("signed download URL", (ThrowingConsumer<Sandbox>) s -> s.downloadUrl("/f")),
                Arguments.of("signed upload URL", (ThrowingConsumer<Sandbox>) s -> s.uploadUrl("/f")));
    }

    @ParameterizedTest(name = "{0}")
    @MethodSource("refusedToolboxCalls")
    void plainHttpToolboxUrlIsRefusedBeforeAnyRequest(String kind, ThrowingConsumer<Sandbox> call) {
        Sandbox sandbox = sandbox(PUBLIC_HTTP + "/toolbox", HTTPS_API, () -> null);
        // The handle and its metadata stay usable.
        assertThat(sandbox.getId()).isEqualTo("sb-1");
        assertThat(sandbox.getToolboxProxyUrl()).isEqualTo(PUBLIC_HTTP + "/toolbox");

        // Nothing listens at the documentation address: a call that tried to reach it would hang.
        Throwable error = assertTimeoutPreemptively(Duration.ofSeconds(5),
                () -> org.assertj.core.api.Assertions.catchThrowable(() -> call.accept(sandbox)));

        assertRefused(error, ApiSuppliedUrl.REFUSED_TOOLBOX_URL_MESSAGE);
        // Refused before the signing key is requested.
        verifyNoInteractions(sandboxApi);
    }

    @Test
    void plainHttpToolboxUrlIsAcceptedUnderAnHttpApiUrl() throws Exception {
        Sandbox sandbox = sandbox(PUBLIC_HTTP + "/toolbox", "http://api.internal/api", () -> null);
        TestSupport.setField(sandbox, "signingKey", "key");
        TestSupport.setField(sandbox, "signingKeyFetchedAt", System.currentTimeMillis());

        assertThat(sandbox.downloadUrl("/f")).startsWith(PUBLIC_HTTP + "/toolbox/sb-1/");
    }

    @Test
    void loopbackToolboxUrlIsUsedWithTheCredential() throws Exception {
        redirecting.enqueue(new MockResponse().setHeader("Content-Type", "application/json").setBody("[]"));
        Sandbox sandbox = sandbox(redirecting.url("/toolbox").toString(), HTTPS_API, () -> null);

        assertThat(sandbox.fs.listFiles("/")).isEmpty();
        assertThat(redirecting.takeRequest(5, TimeUnit.SECONDS).getHeader("Authorization"))
                .isEqualTo("Bearer " + KEY);
    }

    @Test
    void toolboxUrlChangedToPlainHttpOnRefreshIsRefused() throws Exception {
        redirecting.enqueue(new MockResponse().setHeader("Content-Type", "application/json").setBody("[]"));
        Sandbox sandbox = sandbox(redirecting.url("/toolbox").toString(), HTTPS_API, () -> null);
        assertThat(sandbox.fs.listFiles("/")).isEmpty();

        org.mockito.Mockito.when(sandboxApi.getSandbox("sb-1", null, null)).thenReturn(
                TestSupport.sandboxWithToolboxUrl("sb-1", SandboxState.STARTED, PUBLIC_HTTP + "/toolbox"));
        sandbox.refreshData();

        Throwable error = assertTimeoutPreemptively(Duration.ofSeconds(5),
                () -> org.assertj.core.api.Assertions.catchThrowable(() -> sandbox.fs.listFiles("/")));
        assertRefused(error, ApiSuppliedUrl.REFUSED_TOOLBOX_URL_MESSAGE);
        assertThat(redirecting.getRequestCount()).isEqualTo(1);
    }

    @Test
    void plainHttpBuildLogsUrlIsRefusedBeforeAnyRequest() {
        BuildLogStreamer streamer = new BuildLogStreamer(new okhttp3.OkHttpClient(), KEY, HTTPS_API);

        Throwable error = assertTimeoutPreemptively(Duration.ofSeconds(5),
                () -> org.assertj.core.api.Assertions.catchThrowable(() -> streamer.streamLogs(
                        PUBLIC_HTTP + "/logs", "sb-1", line -> { }, () -> false)));

        assertRefused(error, ApiSuppliedUrl.REFUSED_BUILD_LOGS_URL_MESSAGE);
        // A sandbox exists by then: the error names it.
        assertThat(error).hasMessageContaining("Sandbox sb-1 was created");
    }

    @Test
    void plainHttpAnalyticsUrlIsRefusedBeforeAnyRequest() {
        Sandbox sandbox = sandbox("http://localhost:1/toolbox", HTTPS_API, () -> PUBLIC_HTTP + "/analytics");

        Throwable error = assertTimeoutPreemptively(Duration.ofSeconds(5),
                () -> org.assertj.core.api.Assertions.catchThrowable(
                        () -> sandbox.getMetrics(OffsetDateTime.now().minusHours(1), null)));

        assertRefused(error, ApiSuppliedUrl.REFUSED_ANALYTICS_URL_MESSAGE);
        verifyNoInteractions(sandboxApi);
    }

    @Test
    void loopbackAnalyticsUrlIsUsedWithTheCredential() throws Exception {
        redirecting.enqueue(new MockResponse().setHeader("Content-Type", "application/json").setBody("[]"));
        String analyticsUrl = redirecting.url("/").toString();
        Sandbox sandbox = sandbox("http://localhost:1/toolbox", HTTPS_API, () -> analyticsUrl);

        assertThat(sandbox.getMetrics(OffsetDateTime.now().minusHours(1), null)).isEmpty();
        assertThat(redirecting.takeRequest(5, TimeUnit.SECONDS).getHeader("Authorization"))
                .isEqualTo("Bearer " + KEY);
    }

    @Test
    void aRedirectedStreamedDownloadReportsTheRedirectWhateverTheBodySays() {
        redirecting.enqueue(new MockResponse().setResponseCode(302)
                .setHeader("Location", elsewhere.url("/elsewhere").toString())
                .setHeader("Content-Type", "application/json")
                .setBody("{\"statusCode\":404,\"message\":\"not found\"}"));
        Sandbox sandbox = sandbox(redirecting.url("/toolbox").toString(), HTTPS_API, () -> null);

        Throwable error = org.assertj.core.api.Assertions.catchThrowable(
                () -> sandbox.fs.downloadFileStream("/file.txt").close());

        assertNotFollowed(302, error);
        assertThat(((DaytonaException) error).getStatusCode()).isEqualTo(302);
    }

    @Test
    void buildLogsFollowParameterGoesBeforeAFragment() throws Exception {
        redirecting.enqueue(new MockResponse().setBody("line\n"));
        List<String> lines = new ArrayList<String>();

        new BuildLogStreamer(new okhttp3.OkHttpClient(), KEY, HTTPS_API)
                .streamLogs(redirecting.url("/logs?name=a").toString() + "#part", lines::add, () -> false);

        assertThat(lines).containsExactly("line");
        assertThat(redirecting.takeRequest(5, TimeUnit.SECONDS).getPath()).isEqualTo("/logs?name=a&follow=true");
    }

    /**
     * A toolbox client whose sandbox URL check moves the base path to {@code changedTo}, as a
     * refresh running between the check and the request would. Requests are answered locally, and
     * their hosts recorded, so nothing leaves the process.
     */
    private static ApiSuppliedUrl.ToolboxApiClient clientChangedDuringCheck(String changedTo, List<String> hosts) {
        String checked = "https://proxy.example/toolbox";
        java.util.concurrent.atomic.AtomicReference<ApiSuppliedUrl.ToolboxApiClient> ref =
                new java.util.concurrent.atomic.AtomicReference<ApiSuppliedUrl.ToolboxApiClient>();
        ApiSuppliedUrl.ToolboxApiClient client = new ApiSuppliedUrl.ToolboxApiClient(() -> {
            ref.get().setBasePath(changedTo);
            return checked;
        }, HTTPS_API);
        ref.set(client);
        client.setBasePath(checked + "/sb-1");
        client.setHttpClient(new okhttp3.OkHttpClient.Builder().addInterceptor(chain -> {
            hosts.add(chain.request().url().host());
            return new okhttp3.Response.Builder().request(chain.request()).protocol(okhttp3.Protocol.HTTP_1_1)
                    .code(200).message("OK")
                    .body(okhttp3.ResponseBody.create("[]", okhttp3.MediaType.get("application/json")))
                    .build();
        }).build());
        return client;
    }

    @Test
    void aGeneratedRequestUsesTheBasePathThatWasChecked() throws Exception {
        List<String> hosts = new ArrayList<String>();
        ApiSuppliedUrl.ToolboxApiClient client = clientChangedDuringCheck(PUBLIC_HTTP + "/toolbox/sb-1", hosts);

        new io.daytona.toolbox.client.api.FileSystemApi(client).listFiles("/", null);

        assertThat(hosts).containsExactly("proxy.example");
    }

    @Test
    void aHandBuiltRequestGetsTheBasePathThatWasChecked() {
        List<String> hosts = new ArrayList<String>();
        ApiSuppliedUrl.ToolboxApiClient client = clientChangedDuringCheck(PUBLIC_HTTP + "/toolbox/sb-1", hosts);

        assertThat(client.getBasePath()).isEqualTo("https://proxy.example/toolbox/sb-1");
    }

    @Test
    void aRefusedBasePathIsRefusedEvenWhenTheSandboxUrlPasses() {
        List<String> hosts = new ArrayList<String>();
        ApiSuppliedUrl.ToolboxApiClient client = clientChangedDuringCheck(PUBLIC_HTTP + "/toolbox/sb-1", hosts);
        client.setBasePath(PUBLIC_HTTP + "/toolbox/sb-1");

        Throwable error = org.assertj.core.api.Assertions.catchThrowable(
                () -> new io.daytona.toolbox.client.api.FileSystemApi(client).listFiles("/", null));

        assertRefused(error, ApiSuppliedUrl.REFUSED_TOOLBOX_URL_MESSAGE);
        assertThat(hosts).isEmpty();
    }
}
