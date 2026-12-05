// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.times;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.verifyNoMoreInteractions;
import static org.mockito.Mockito.when;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import io.daytona.api.client.model.SandboxState;
import io.daytona.sdk.exception.DaytonaException;
import io.daytona.sdk.model.CreateSandboxFromImageParams;
import io.daytona.sdk.model.CreateSandboxFromSnapshotParams;
import io.daytona.sdk.model.CreateSandboxParams;
import io.daytona.sdk.model.Resources;
import io.daytona.toolbox.client.api.ServerApi;
import io.daytona.toolbox.client.model.UpdateEnvRequest;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Base64;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.TimeUnit;
import java.util.logging.Handler;
import java.util.logging.Level;
import java.util.logging.LogRecord;
import java.util.logging.Logger;
import java.util.stream.Stream;
import okhttp3.WebSocket;
import okhttp3.WebSocketListener;
import okhttp3.mockwebserver.MockResponse;
import okhttp3.mockwebserver.MockWebServer;
import okhttp3.mockwebserver.RecordedRequest;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.Arguments;
import org.junit.jupiter.params.provider.EnumSource;
import org.junit.jupiter.params.provider.MethodSource;
import org.junit.jupiter.params.provider.ValueSource;
import org.mockito.ArgumentCaptor;

class RawCredentialWarningTest {
    private static final ObjectMapper JSON = new ObjectMapper();
    private static final String MESSAGE =
            "A sandbox environment variable may contain a raw API key, token, password, or other secret. "
            + "Raw environment values are readable by sandbox code and may be persisted. "
            + "Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; "
            + "otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. "
            + "https://www.daytona.io/docs/en/secrets/";

    private final Logger logger = Logger.getLogger("io.daytona.sdk");
    private final List<LogRecord> warnings = new ArrayList<>();
    private final Handler handler = new Handler() {
        @Override
        public void publish(LogRecord record) {
            if (record.getLevel().intValue() >= Level.WARNING.intValue()) {
                warnings.add(record);
            }
        }

        @Override
        public void flush() {
        }

        @Override
        public void close() {
        }
    };
    private MockWebServer server;
    private Daytona daytona;
    private Level previousLevel;
    private boolean previousParentHandlers;

    @BeforeEach
    @SuppressWarnings("deprecation")
    void setUp() {
        server = new MockWebServer();
        daytona = new Daytona(new DaytonaConfig.Builder()
                .apiKey("test-key")
                .apiUrl(server.url("/api").toString())
                .useDeprecatedPolling(true)
                .build());
        previousLevel = logger.getLevel();
        previousParentHandlers = logger.getUseParentHandlers();
        logger.setLevel(Level.ALL);
        logger.setUseParentHandlers(false);
        logger.addHandler(handler);
    }

    @AfterEach
    void tearDown() throws Exception {
        logger.removeHandler(handler);
        logger.setLevel(previousLevel);
        logger.setUseParentHandlers(previousParentHandlers);
        daytona.close();
        server.close();
    }

    @ParameterizedTest(name = "{index}: {0}, warning={2}")
    @MethodSource("environmentCases")
    void classifiesCredentialsWithoutChangingExecution(String name, String value, boolean warn) throws Exception {
        Sandbox sandbox = sandbox();
        Map<String, String> env = Collections.singletonMap(name, value);
        server.enqueue(jsonResponse("{\"exitCode\":0,\"result\":\"ok\"}"));

        io.daytona.sdk.model.ExecuteResponse result = sandbox.getProcess()
                .executeCommand("printf ok", null, env, null);

        assertThat(result.getExitCode()).isZero();
        assertThat(result.getResult()).isEqualTo("ok");
        assertThat(env).containsExactlyEntriesOf(Collections.singletonMap(name, value));
        assertEnv(request(), "envs", env);
        assertThat(server.getRequestCount()).isEqualTo(2);
        assertWarnings(warn ? 1 : 0);
    }

    private static Stream<Arguments> environmentCases() {
        List<Arguments> cases = new ArrayList<>();
        for (String name : Arrays.asList("ANTHROPIC_API_KEY", "anthropic_auth_token",
                "Claude_Code_OAuth_Token", "OPENROUTER_API_KEY", "OTHER_ANTHROPIC_API_KEY",
                "X_ANTHROPIC_API_KEY", "OPENROUTER_API_KEY_EXTRA", " ANTHROPIC_API_KEY ",
                "OPENAI_API_KEY", "ACME_API_KEY", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY",
                "AWS_SESSION_TOKEN", "DATABASE_PASSWORD", "DATABASE_PASS", "DB_PWD", "CLIENT_SECRET",
                "JWT_SIGNING_KEY", "ENCRYPTION_KEY", "SESSION_COOKIE", "CREDENTIALS", "API_KEY_PRIMARY",
                "SECRET_VALUE", "myApiKey", "myClientSecret", "service.Authorization", "CUSTOM-PASSWD",
                "PASSPHRASE", "AUTH", "PRIVATEKEY", "SIGNINGKEY", "MASTERKEY", "SSHKEY", "ACCESSKEY",
                "SECRETKEY", "ENCRYPTIONKEY", "serviceCredential", "serviceCredentials",
                "serviceAuthorization")) {
            cases.add(Arguments.of(name, "  synthetic-credential  ", true));
        }
        String tokenBody = "Ab3_".repeat(5);
        String syntheticJwt = String.join(".", "eyJ" + "h".repeat(9), "c".repeat(12), "s".repeat(12));
        cases.add(Arguments.of("CLAUDE_CODE_OAUTH_TOKEN", syntheticJwt, true));
        cases.add(Arguments.of("CUSTOM", syntheticJwt, true));
        cases.add(Arguments.of("PUBLIC_KEY", syntheticJwt, true));
        cases.add(Arguments.of("CUSTOM", String.join(".", "eyJ" + "h".repeat(9), "short", "s".repeat(12)),
                false));
        cases.add(Arguments.of("CUSTOM", syntheticJwt + ".extra", false));
        cases.add(Arguments.of("CUSTOM_ANTHROPIC", anthropicPrefix() + "synthetic", true));
        cases.add(Arguments.of("CUSTOM_ROUTER", " \t" + routerPrefix() + "synthetic\n", true));
        cases.add(Arguments.of("ANTHROPIC_API_KEY", anthropicPrefix(), true));
        cases.add(Arguments.of("OPENROUTER_API_KEY", routerPrefix(), true));
        for (String prefix : Arrays.asList("sk-", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
                "glpat-", "npm_", "sk_live_", "sk_test_", "rk_live_", "rk_test_", "xoxb-", "xoxp-",
                "xoxa-", "xoxr-", "xoxs-", "xapp-", "AIza", "ya29.")) {
            cases.add(Arguments.of("CUSTOM", String.join("", prefix, tokenBody), true));
        }
        for (String prefix : Arrays.asList("sk-", "github_pat_", "ya29.")) {
            cases.add(Arguments.of("CUSTOM", String.join("", prefix, tokenBody.substring(1)), false));
            cases.add(Arguments.of("CUSTOM", String.join("", prefix, tokenBody, "%"), false));
        }
        cases.add(Arguments.of("TOKEN_FILE", String.join("", "ghp_", tokenBody), true));
        cases.add(Arguments.of("PUBLIC_KEY", String.join("", "sk-", tokenBody), true));
        for (String prefix : Arrays.asList("AKIA", "ASIA")) {
            cases.add(Arguments.of("CUSTOM", String.join("", prefix, "AB12".repeat(4)), true));
        }
        cases.add(Arguments.of("CUSTOM", String.join("", "AKIA", "AB12".repeat(4), "X"), false));
        cases.add(Arguments.of("CUSTOM", String.join("", "akia", "AB12".repeat(4)), false));
        for (String prefix : Arrays.asList("dtn_", "dtno_", "dtnv_")) {
            for (int length : Arrays.asList(32, 64)) {
                cases.add(Arguments.of("CUSTOM", String.join("", prefix, "a1".repeat(length / 2)), true));
            }
        }
        cases.add(Arguments.of("CUSTOM", String.join("", "dtni_", "Ab3_".repeat(10), "xY-"), true));
        cases.add(Arguments.of("CUSTOM", String.join("", "dtn_", "a1".repeat(15)), false));
        cases.add(Arguments.of("CUSTOM", String.join("", "dtno_", "A1".repeat(16)), false));
        cases.add(Arguments.of("CUSTOM", String.join("", "dtni_", "Ab3_".repeat(10), "xY"), false));
        for (String label : Arrays.asList("PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY",
                "DSA PRIVATE KEY", "OPENSSH PRIVATE KEY", "ENCRYPTED PRIVATE KEY", "PGP PRIVATE KEY BLOCK")) {
            cases.add(Arguments.of("CUSTOM", pem(label, "c3ludGhldGlj"), true));
        }
        String privatePem = pem("PRIVATE KEY", "c3ludGhldGlj");
        cases.add(Arguments.of("PUBLIC_KEY", privatePem, true));
        cases.add(Arguments.of("TOKEN_FILE", privatePem, true));
        cases.add(Arguments.of("CUSTOM", "{\"private_key\":\"" + privatePem.replace("\n", "\\n") + "\"}", true));
        cases.add(Arguments.of("CUSTOM", pem("PRIVATE KEY", " \t"), false));
        cases.add(Arguments.of("CUSTOM", privatePem.replace("END PRIVATE KEY", "END RSA PRIVATE KEY"), false));
        cases.add(Arguments.of("CUSTOM", String.join("", "-----", "BEGIN ", "PRIVATE KEY", "-----"), false));
        cases.add(Arguments.of("CUSTOM", pem("PUBLIC KEY", "c3ludGhldGlj"), false));
        cases.add(Arguments.of("PUBLIC_KEY", pem("PUBLIC KEY", "c3ludGhldGlj"), false));
        cases.add(Arguments.of("CUSTOM", pem("CERTIFICATE", "c3ludGhldGlj"), false));
        for (String value : Arrays.asList("", " \t\n", " TeSt ", "DUMMY", "placeholder",
                "your-api-key", "YOUR_API_KEY", "ChangeMe", "http://example.test/key",
                "https://example.test/key", "/run/credential", "./credential", "../credential",
                "~/credential", "C:\\credential", "z:/credential", " dtn_secret_placeholder ",
                "dtn_secret_" + anthropicPrefix() + "synthetic")) {
            cases.add(Arguments.of("ANTHROPIC_API_KEY", value, false));
        }
        for (String name : Arrays.asList("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN",
                "CLAUDE_CODE_OAUTH_TOKEN", "OPENROUTER_API_KEY")) {
            for (String value : Arrays.asList("HTTP://example.test/key", "HTTPS://example.test/key",
                    "hTtPs://example.test/key", "\\\\server\\share\\credential", "\\credential",
                    ".\\credential", "..\\credential", "~\\credential")) {
                cases.add(Arguments.of(name, value, false));
            }
        }
        cases.add(Arguments.of("ANTHROPIC_API_KEY", " dtns_placeholder ", false));
        cases.add(Arguments.of("CLAUDE_CODE_OAUTH_TOKEN", " rlps_placeholder ", false));
        cases.add(Arguments.of("CUSTOM", "dtns_" + syntheticJwt, false));
        cases.add(Arguments.of("CUSTOM", "rlps_" + privatePem, false));
        for (String name : Arrays.asList("CUSTOM", "ANTHROPIC_API_KEY_FILE", "LOG_LEVEL", "MONKEY",
                "KEYBOARD_LAYOUT", "TOKENIZERS_PARALLELISM", "MAX_TOKENS", "CLIENT_ID", "PUBLIC_KEY",
                "SSH_PUBLIC_KEY", "STRIPE_PUBLISHABLE_KEY", "GOOGLE_APPLICATION_CREDENTIALS_FILE",
                "publickey", "publishablekey", "SSH.PUBLIC-KEY")) {
            cases.add(Arguments.of(name, "ordinary-value", false));
        }
        for (String suffix : Arrays.asList("ID", "NAME", "TYPE", "METHOD", "SCHEME", "TTL", "PATH",
                "FILE", "FILENAME", "DIR", "DIRECTORY", "URL", "URI", "ENDPOINT", "HOST", "DOMAIN",
                "PORT", "COUNT", "LENGTH", "SIZE", "LIMIT", "ENABLED", "DISABLED", "REQUIRED",
                "PRESENT", "EXISTS", "FORMAT", "ALGORITHM", "VERSION", "EXPIRY", "EXPIRES", "DURATION",
                "TIMEOUT", "PREFIX", "SUFFIX", "REF", "REFERENCE", "ARN", "POLICY", "SECURE",
                "HTTPONLY", "SAMESITE")) {
            cases.add(Arguments.of("SERVICE_TOKEN_" + suffix, "ordinary-value", false));
        }
        for (String value : Arrays.asList(
                "postgresql://user:ordinary-pass@db.example.test/database",
                "mysql://user:ordinary-pass@db.example.test/database",
                "redis://:ordinary-pass@cache.example.test/0",
                "https://user:ordinary-pass@example.test/path",
                "https://opaque-token@example.test/path",
                "HtTpS://user:ordinary-pass@example.test/path",
                "https://first@user:ordinary-pass@example.test/path",
                "https://user:bad%ZZ@example.test/path",
                "https://example.test:8443/?api_key=ordinary-value",
                "https://example.test/?token=ordinary-value",
                "https://example.test/?password=ordinary-value",
                "https://example.test/?CLIENT_SECRET=ordinary-value",
                "https://example.test/?myApiKey=ordinary-value",
                "https://example.test/?API_KEY_PRIMARY=ordinary-value",
                "https://example.test/?KEY=ordinary-value",
                "https://example.test/?sig=ordinary-value",
                "https://example.test/?X-Amz-Signature=ordinary-value",
                "https://example.test/?safe=ordinary&token=ordinary-value&other=preserved",
                "https://example.test/?token=ordinary=value#token=dummy",
                "https://example.test/?token=bad%ZZ",
                "https://example.test/?PUBLIC_KEY=" + String.join("", "ghp_", tokenBody),
                "https://example.test/?TOKEN_FILE=" + syntheticJwt,
                "https://example.test/?download=" + privatePem)) {
            cases.add(Arguments.of("CUSTOM", value, true));
        }
        for (String value : Arrays.asList(
                "postgresql://db.example.test/database", "mysql://db.example.test:3306/database",
                "redis://cache.example.test:6379/0", "https://example.test:8443/path",
                "custom+scheme://example.test/path", "https://user:@example.test/path",
                "https://:@example.test/path", "https://@example.test/path",
                "https://user:dtn_secret_placeholder@example.test/path",
                "https://user:dtns_placeholder@example.test/path",
                "https://user:rlps_placeholder@example.test/path",
                "https://dtns_placeholder@example.test/path",
                "https://user:dummy@example.test/path",
                "https://example.test/?api_key=dtn_secret_placeholder",
                "https://example.test/?token=dtns_placeholder",
                "https://example.test/?password=rlps_placeholder",
                "https://example.test/?token=ChangeMe", "https://example.test/?sig=placeholder",
                "https://example.test/?api_key=", "https://example.test/?token",
                "https://example.test/?ordinary=value&limit=20",
                "https://example.test/?TOKEN_TTL=300&SECRET_NAME=ordinary&PUBLIC_KEY=ordinary",
                "https://example.test/?ordinary=bad%ZZ",
                "https://example.test/?next=https://user:ordinary-pass@other.example.test/path",
                "https://example.test/path#token=ordinary-value",
                "https://example.test/path#fragment?token=ordinary-value")) {
            cases.add(Arguments.of("DATABASE_PASSWORD", value, false));
        }
        cases.add(Arguments.of("CUSTOM", "https://example.test/?" + "mode=ordinary&".repeat(3000), false));
        cases.add(Arguments.of("CUSTOM", "https://example.test/?" + "flag&".repeat(10000), false));
        String privateBegin = String.join("", "-----", "BEGIN ", "PRIVATE KEY", "-----");
        String mismatchedEnd = String.join("", "-----", "END ", "RSA PRIVATE KEY", "-----");
        cases.add(Arguments.of("CUSTOM", (privateBegin + "\n").repeat(1500) + mismatchedEnd, false));
        cases.add(Arguments.of("CUSTOM", anthropicPrefix(), false));
        cases.add(Arguments.of("CUSTOM", routerPrefix(), false));
        cases.add(Arguments.of("CUSTOM", "SK-ANT-synthetic", false));
        cases.add(Arguments.of("CUSTOM", String.join("", "pk_live_", tokenBody), false));
        cases.add(Arguments.of("CUSTOM", String.join("", "pk_test_", tokenBody), false));
        cases.add(Arguments.of("ANTHROPIC_AUTH_TOKEN", "test-with-suffix", true));
        cases.add(Arguments.of("OPENROUTER_API_KEY", "C:relative", true));
        return cases.stream();
    }

    @ParameterizedTest
    @EnumSource(Operation.class)
    void warnsOncePerOperationWithoutDisclosingOrChangingEnvironment(Operation operation) throws Exception {
        Map<String, String> values = new LinkedHashMap<>();
        values.put("ANTHROPIC_API_KEY", "  synthetic-provider-credential  ");
        values.put(anthropicPrefix() + "custom-name", routerPrefix() + "synthetic-credential");
        values.put("ORDINARY", "preserved");
        Map<String, String> env = Collections.unmodifiableMap(values);
        Map<String, String> original = new LinkedHashMap<>(env);

        for (int invocation = 1; invocation <= 2; invocation++) {
            int requestsBefore = server.getRequestCount();
            perform(operation, env);
            assertThat(env).isEqualTo(original);
            assertThat(server.getRequestCount() - requestsBefore)
                    .isEqualTo(operation == Operation.CREATE_SNAPSHOT || operation == Operation.CREATE_IMAGE ? 1 : 2);
            assertWarnings(invocation);
        }
    }

    @ParameterizedTest
    @ValueSource(booleans = {false, true})
    void updateEnvChecksOnlySetValuesAtGeneratedClientBoundary(boolean setCredentials) throws Exception {
        Sandbox sandbox = sandbox();
        // The generated UpdateEnv request lacks its JSON media type (#845); keep this SDK boundary
        // until that wire defect is fixed, without changing the generated client or request here.
        ServerApi serverApi = mock(ServerApi.class);
        TestSupport.setField(sandbox, "serverApi", serverApi);
        when(serverApi.updateEnv(any(UpdateEnvRequest.class)))
                .thenReturn(Collections.singletonMap("message", "Environment updated successfully"));
        Map<String, String> values = new LinkedHashMap<>();
        values.put("ANTHROPIC_API_KEY", "  synthetic-provider-credential  ");
        values.put(anthropicPrefix() + "custom-name", routerPrefix() + "synthetic-credential");
        Map<String, String> original = new LinkedHashMap<>(values);
        Map<String, String> env = setCredentials ? Collections.unmodifiableMap(values) : null;
        List<String> unset = Arrays.asList("ANTHROPIC_API_KEY", anthropicPrefix() + "synthetic-unset-name");

        for (int invocation = 1; invocation <= 2; invocation++) {
            sandbox.updateEnv(env, unset);
            assertWarnings(setCredentials ? invocation : 0);
        }

        ArgumentCaptor<UpdateEnvRequest> requests = ArgumentCaptor.forClass(UpdateEnvRequest.class);
        verify(serverApi, times(2)).updateEnv(requests.capture());
        verifyNoMoreInteractions(serverApi);
        assertThat(requests.getAllValues()).allSatisfy(request -> {
            if (setCredentials) {
                assertThat(request.getSet()).containsExactlyEntriesOf(original);
            } else {
                assertThat(request.getSet()).isNullOrEmpty();
            }
            assertThat(request.getUnset()).containsExactlyElementsOf(unset);
        });
        assertThat(values).containsExactlyEntriesOf(original);
        assertThat(server.getRequestCount()).isEqualTo(1);
    }

    private void perform(Operation operation, Map<String, String> env) throws Exception {
        if (operation == Operation.CREATE_SNAPSHOT || operation == Operation.CREATE_IMAGE) {
            CreateSandboxParams params = operation == Operation.CREATE_SNAPSHOT
                    ? new CreateSandboxFromSnapshotParams() : new CreateSandboxFromImageParams();
            params.setEnvVars(env);
            params.setSecrets(Collections.singletonMap("ANTHROPIC_API_KEY", "provider-secret"));
            enqueueSandbox();
            Sandbox created = operation == Operation.CREATE_SNAPSHOT
                    ? daytona.create((CreateSandboxFromSnapshotParams) params)
                    : daytona.create((CreateSandboxFromImageParams) params);
            assertThat(created.getId()).isEqualTo("sandbox-1");
            JsonNode body = JSON.readTree(request().getBody().readUtf8());
            assertThat(body.get("env")).isEqualTo(JSON.valueToTree(env));
            assertThat(body.get("secrets")).isEqualTo(JSON.valueToTree(
                    Collections.singletonList(Collections.singletonMap("ANTHROPIC_API_KEY", "provider-secret"))));
            return;
        }

        Sandbox sandbox = sandbox();
        switch (operation) {
            case EXECUTE:
                server.enqueue(jsonResponse("{\"exitCode\":0,\"result\":\"ok\"}"));
                assertThat(sandbox.getProcess().executeCommand("printf ok", null, env, null).getResult()).isEqualTo("ok");
                assertEnv(request(), "envs", env);
                break;
            case CODE_RUN:
                server.enqueue(jsonResponse("{\"exitCode\":0,\"result\":\"ok\"}"));
                assertThat(sandbox.getProcess().codeRun("print('ok')", env, null).getResult()).isEqualTo("ok");
                assertEnv(request(), "envs", env);
                break;
            case PTY:
                server.enqueue(new MockResponse().withWebSocketUpgrade(new WebSocketListener() {
                    @Override
                    public void onOpen(WebSocket socket, okhttp3.Response response) {
                        socket.send("{\"type\":\"control\",\"status\":\"connected\"}");
                    }

                    @Override
                    public void onClosing(WebSocket socket, int code, String reason) {
                        socket.close(code, reason);
                    }
                }));
                PtyHandle handle = sandbox.getProcess().createPty(new PtyCreateOptions().setId("pty-1").setEnvs(env));
                try {
                    assertThat(handle.getSessionId()).isEqualTo("pty-1");
                    String protocols = request().getHeader("Sec-WebSocket-Protocol");
                    assertThat(protocols).isNotNull();
                    String encoded = Arrays.stream(protocols.split(", *"))
                            .filter(value -> value.startsWith("X-Daytona-Pty-Envs~"))
                            .findFirst().orElseThrow(AssertionError::new)
                            .substring("X-Daytona-Pty-Envs~".length());
                    assertThat(JSON.readTree(new String(Base64.getUrlDecoder().decode(encoded), StandardCharsets.UTF_8)))
                            .isEqualTo(JSON.valueToTree(env));
                } finally {
                    handle.disconnect();
                }
                break;
            default:
                throw new AssertionError(operation);
        }
    }

    @Test
    void ignoresCommandSourceAndSecretAttachments() throws Exception {
        Sandbox sandbox = sandbox();
        String source = anthropicPrefix() + "synthetic-source";
        server.enqueue(jsonResponse("{\"exitCode\":0,\"result\":\"ok\"}"));
        assertThat(sandbox.getProcess().executeCommand("echo " + source).getResult()).isEqualTo("ok");
        request();
        server.enqueue(jsonResponse("{\"exitCode\":0,\"result\":\"ok\"}"));
        assertThat(sandbox.getProcess().codeRun("print('" + source + "')").getResult()).isEqualTo("ok");
        request();
        CreateSandboxFromSnapshotParams params = new CreateSandboxFromSnapshotParams();
        params.setSecrets(Collections.singletonMap("ANTHROPIC_API_KEY", source));
        enqueueSandbox();
        assertThat(daytona.create(params).getId()).isEqualTo("sandbox-1");
        request();

        assertThat(server.getRequestCount()).isEqualTo(4);
        assertWarnings(0);
    }

    @ParameterizedTest
    @ValueSource(booleans = {false, true})
    void rejectsInvalidCreateOptionsBeforeWarning(boolean resourceConflict) {
        CreateSandboxFromImageParams params = new CreateSandboxFromImageParams();
        params.setEnvVars(Collections.singletonMap("ANTHROPIC_API_KEY", "synthetic-credential"));
        if (resourceConflict) {
            Resources resources = new Resources();
            resources.setCpu(1);
            resources.setCpuPerNode(Collections.singletonList(1));
            params.setResources(resources);
        } else {
            params.setTtlMinutes(-1);
        }

        assertThatThrownBy(() -> daytona.create(params))
                .isInstanceOf(resourceConflict ? DaytonaException.class : IllegalArgumentException.class);
        assertWarnings(0);
        assertThat(server.getRequestCount()).isZero();
    }

    private Sandbox sandbox() throws Exception {
        enqueueSandbox();
        Sandbox sandbox = daytona.get("sandbox-1");
        request();
        return sandbox;
    }

    private void enqueueSandbox() {
        server.enqueue(jsonResponse(TestSupport.sandboxWithToolboxUrl("sandbox-1", SandboxState.STARTED,
                server.url("/toolbox").toString()).toJson()));
    }

    private static MockResponse jsonResponse(String body) {
        return new MockResponse().setHeader("Content-Type", "application/json").setBody(body);
    }

    private RecordedRequest request() throws InterruptedException {
        RecordedRequest request = server.takeRequest(2, TimeUnit.SECONDS);
        assertThat(request).isNotNull();
        return request;
    }

    private static void assertEnv(RecordedRequest request, String field, Map<String, String> env) throws Exception {
        assertThat(JSON.readTree(request.getBody().readUtf8()).get(field)).isEqualTo(JSON.valueToTree(env));
    }

    private void assertWarnings(int count) {
        assertThat(warnings).hasSize(count).allSatisfy(warning -> {
            assertThat(warning.getLevel()).isEqualTo(Level.WARNING);
            assertThat(warning.getMessage()).isEqualTo(MESSAGE);
            assertThat(warning.getParameters()).isNull();
            assertThat(warning.getThrown()).isNull();
        });
    }

    private static String anthropicPrefix() {
        return String.join("-", "sk", "ant", "");
    }

    private static String routerPrefix() {
        return String.join("-", "sk", "or", "v1", "");
    }

    private static String pem(String label, String content) {
        return String.join("\n", String.join("", "-----", "BEGIN ", label, "-----"), content,
                String.join("", "-----", "END ", label, "-----"));
    }

    private enum Operation {
        CREATE_SNAPSHOT, CREATE_IMAGE, EXECUTE, CODE_RUN, PTY
    }
}
