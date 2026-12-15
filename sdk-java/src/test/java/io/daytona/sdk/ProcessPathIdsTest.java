// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaBadRequestException;
import io.daytona.sdk.model.SessionExecuteRequest;
import io.daytona.toolbox.client.api.ProcessApi;
import io.daytona.toolbox.client.model.PtySessionInfo;
import okhttp3.OkHttpClient;
import okhttp3.WebSocket;
import okhttp3.WebSocketListener;
import okhttp3.mockwebserver.Dispatcher;
import okhttp3.mockwebserver.MockResponse;
import okhttp3.mockwebserver.MockWebServer;
import okhttp3.mockwebserver.RecordedRequest;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.Arguments;
import org.junit.jupiter.params.provider.MethodSource;
import org.junit.jupiter.params.provider.ValueSource;

import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.stream.Stream;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

/**
 * Hand-built toolbox URLs carry every id as one path segment, so the request
 * never leaves the selected sandbox's prefix, and unusable ids are refused
 * before any request.
 */
class ProcessPathIdsTest {
    private static final String PREFIX = "/toolbox/sandbox-a/";

    private MockWebServer server;
    private final List<String> requests = new CopyOnWriteArrayList<String>();
    private volatile String body = "{}";

    /** Each id with the one path segment it must become, written out literally. */
    static Stream<Arguments> unsafeIds() {
        return Stream.of(
                Arguments.of("../../../sandbox-b/process/pty/x", "..%2F..%2F..%2Fsandbox-b%2Fprocess%2Fpty%2Fx"),
                Arguments.of("../../../../../sandbox-b/process/session/s/command/c",
                        "..%2F..%2F..%2F..%2F..%2Fsandbox-b%2Fprocess%2Fsession%2Fs%2Fcommand%2Fc"),
                Arguments.of("..%2F..%2F..%2Fsandbox-b", "..%252F..%252F..%252Fsandbox-b"),
                Arguments.of("x/../../..", "x%2F..%2F..%2F.."),
                Arguments.of("x?follow=false", "x%3Ffollow%3Dfalse"),
                Arguments.of("x#frag", "x%23frag"),
                Arguments.of("a b", "a%20b"));
    }


    /** JSON string content for {@code id}: characters outside printable ASCII as JSON escapes. */
    private static String jsonText(String id) {
        StringBuilder out = new StringBuilder();
        for (char c : id.toCharArray()) {
            if (c < 0x20 || c > 0x7e) out.append(String.format("\\u%04x", (int) c));
            else out.append(c);
        }
        return out.toString();
    }

    private static String ptyInfo(String id) {
        return "{\"id\":\"" + jsonText(id) + "\",\"active\":true,\"cols\":100,\"rows\":30,"
                + "\"createdAt\":\"2026-01-01T00:00:00Z\",\"cwd\":\"/\",\"envs\":{},\"lazyStart\":false}";
    }

    @BeforeEach
    void startServer() throws Exception {
        server = new MockWebServer();
        server.setDispatcher(new Dispatcher() {
            @Override
            public MockResponse dispatch(RecordedRequest request) {
                String path = request.getPath();
                requests.add(path);
                if ("websocket".equalsIgnoreCase(request.getHeader("Upgrade"))) {
                    boolean pty = path.endsWith("/connect");
                    return new MockResponse().withWebSocketUpgrade(new WebSocketListener() {
                        @Override
                        public void onOpen(WebSocket socket, okhttp3.Response response) {
                            if (pty) {
                                socket.send("{\"type\":\"control\",\"status\":\"connected\"}");
                            } else {
                                socket.close(1000, "done");
                            }
                        }

                        @Override
                        public void onClosing(WebSocket socket, int code, String reason) {
                            socket.close(code, reason);
                        }
                    });
                }
                String response = "DELETE".equals(request.getMethod()) ? "{}" : body;
                return new MockResponse().setHeader("Content-Type", "application/json").setBody(response);
            }
        });
        server.start();
    }

    @AfterEach
    void stopServer() throws Exception {
        server.shutdown();
    }

    private Process process() {
        Sandbox sandbox = TestSupport.mockSandbox(
                server.url("/toolbox/sandbox-a").toString(), "python", "test-key", new OkHttpClient());
        return new Process(new ProcessApi(sandbox.getToolboxApiClient()), sandbox);
    }

    @ParameterizedTest
    @MethodSource("unsafeIds")
    void connectPtyKeepsIdInOneSegmentAndHandleReusesIt(String id, String segment) {
        body = ptyInfo("pty");
        PtyHandle handle = process().connectPty(id);
        handle.resize(100, 30);
        handle.kill();
        handle.disconnect();

        assertThat(requests).containsExactly(
                PREFIX + "process/pty/" + segment + "/connect",
                PREFIX + "process/pty/" + segment + "/resize",
                PREFIX + "process/pty/" + segment);
    }

    @ParameterizedTest
    @MethodSource("unsafeIds")
    void streamingSessionCommandLogsKeepIdsInOneSegment(String id, String segment) {
        process().getSessionCommandLogs(id, id, chunk -> { }, chunk -> { });

        assertThat(requests).containsExactly(
                PREFIX + "process/session/" + segment + "/command/" + segment + "/logs?follow=true");
    }

    @ParameterizedTest
    @MethodSource("unsafeIds")
    void commandIdReturnedByToolboxIsStreamedUnderSandboxPrefix(String cmdId, String segment) {
        body = "{\"cmdId\":\"" + cmdId + "\"}";
        Process process = process();

        String returned = process.executeSessionCommand("s1", new SessionExecuteRequest("echo", true)).getCmdId();
        process.getSessionCommandLogs("s1", returned, chunk -> { }, chunk -> { });

        assertThat(returned).isEqualTo(cmdId);
        assertThat(requests).containsExactly(
                PREFIX + "process/session/s1/exec",
                PREFIX + "process/session/s1/command/" + segment + "/logs?follow=true");
    }

    @ParameterizedTest
    @MethodSource("unsafeIds")
    void ptyIdListedByToolboxIsConnectedUnderSandboxPrefix(String id, String segment) {
        body = "{\"sessions\":[" + ptyInfo(id) + "]}";
        Process process = process();

        List<PtySessionInfo> sessions = process.listPtySessions();
        PtyHandle handle = process.connectPty(sessions.get(0).getId());
        handle.disconnect();

        assertThat(requests).containsExactly(
                PREFIX + "process/pty",
                PREFIX + "process/pty/" + segment + "/connect");
    }

    @ParameterizedTest
    @ValueSource(strings = {"", ".", "..", " ", "\u00a0", "\u2007\t", "a\ud800"})
    void unusableIdsAreRefusedBeforeAnyRequest(String id) {
        Process process = process();

        assertThatThrownBy(() -> process.connectPty(id)).isInstanceOf(DaytonaBadRequestException.class);
        assertThatThrownBy(() -> process.getSessionCommandLogs(id, "c1", chunk -> { }, chunk -> { }))
                .isInstanceOf(DaytonaBadRequestException.class);
        assertThatThrownBy(() -> process.getSessionCommandLogs("s1", id, chunk -> { }, chunk -> { }))
                .isInstanceOf(DaytonaBadRequestException.class);
        assertThatThrownBy(() -> process.getSessionCommandLogs(id, "c1")).isInstanceOf(DaytonaBadRequestException.class);
        assertThatThrownBy(() -> process.getSessionCommandLogs("s1", id)).isInstanceOf(DaytonaBadRequestException.class);
        if (!id.isEmpty()) { // an empty id makes createPty generate one
            assertThatThrownBy(() -> process.createPty(new PtyCreateOptions().setId(id)))
                    .isInstanceOf(DaytonaBadRequestException.class);
        }
        assertThat(requests).isEmpty();
    }

    @ParameterizedTest
    @ValueSource(strings = {"", ".", "..", " ", "\u00a0", "a\ud800"})
    void generatedClientCallsRefuseUnusableIds(String id) {
        Process process = process();
        java.util.Map<String, Runnable> calls = new java.util.LinkedHashMap<>();
        calls.put("createSession", () -> process.createSession(id));
        calls.put("getSession", () -> process.getSession(id));
        calls.put("executeSessionCommand", () -> process.executeSessionCommand(id, new SessionExecuteRequest("echo", true)));
        calls.put("getSessionCommand(session)", () -> process.getSessionCommand(id, "c1"));
        calls.put("getSessionCommand(command)", () -> process.getSessionCommand("s1", id));
        calls.put("sendSessionCommandInput(session)", () -> process.sendSessionCommandInput(id, "c1", "x"));
        calls.put("sendSessionCommandInput(command)", () -> process.sendSessionCommandInput("s1", id, "x"));
        calls.put("deleteSession", () -> process.deleteSession(id));
        calls.put("getPtySessionInfo", () -> process.getPtySessionInfo(id));
        calls.put("resizePtySession", () -> process.resizePtySession(id, 80, 24));
        calls.put("killPtySession", () -> process.killPtySession(id));

        calls.forEach((name, call) -> assertThatThrownBy(call::run).as(name)
                .isInstanceOf(DaytonaBadRequestException.class));
        assertThat(requests).isEmpty();
    }

    static Stream<String> unusableReturnedIds() {
        return Stream.of(".", "..", " ", "\u00a0", "a\ud800");
    }

    @ParameterizedTest
    @MethodSource("unusableReturnedIds")
    void unusableCommandIdReturnedByToolboxIsRefusedBeforeFollowUpRequest(String cmdId) {
        body = "{\"cmdId\":\"" + jsonText(cmdId) + "\"}";
        Process process = process();

        String returned = process.executeSessionCommand("s1", new SessionExecuteRequest("echo", true)).getCmdId();

        assertThat(returned).isEqualTo(cmdId);
        assertThatThrownBy(() -> process.getSessionCommandLogs("s1", returned, chunk -> { }, chunk -> { }))
                .isInstanceOf(DaytonaBadRequestException.class);
        assertThatThrownBy(() -> process.getSessionCommandLogs("s1", returned))
                .isInstanceOf(DaytonaBadRequestException.class);
        assertThat(requests).containsExactly(PREFIX + "process/session/s1/exec");
    }

    @ParameterizedTest
    @MethodSource("unusableReturnedIds")
    void unusablePtyIdListedByToolboxIsRefusedBeforeConnecting(String id) {
        body = "{\"sessions\":[" + ptyInfo(id) + "]}";
        Process process = process();

        String listed = process.listPtySessions().get(0).getId();
        assertThat(listed).isEqualTo(id);

        assertThatThrownBy(() -> process.connectPty(listed)).isInstanceOf(DaytonaBadRequestException.class);
        assertThat(requests).containsExactly(PREFIX + "process/pty");
    }

    @Test
    void nullIdIsRefusedBeforeAnyRequest() {
        assertThatThrownBy(() -> process().connectPty(null))
                .isInstanceOf(DaytonaBadRequestException.class)
                .hasMessage("sessionId must be a string");
        assertThat(requests).isEmpty();
    }

    @Test
    void reservedCharactersArePercentEncoded() {
        assertThat(PathSegment.encode("a b+/?#%~*", "id")).isEqualTo("a%20b%2B%2F%3F%23%25~%2A");
    }

    static Stream<String> pythonWhitespaceIds() {
        // Python's str.isspace() set, the same in every SDK.
        int[] space = {0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x85, 0xa0, 0x1680,
            0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
            0x2028, 0x2029, 0x202f, 0x205f, 0x3000};
        return Stream.concat(java.util.Arrays.stream(space).mapToObj(Character::toString),
                Stream.of("\u3000\u2028\t"));
    }

    @ParameterizedTest
    @MethodSource("pythonWhitespaceIds")
    void whitespaceOnlyIdsAreRefused(String id) {
        assertThatThrownBy(() -> PathSegment.encode(id, "id"))
                .isInstanceOf(DaytonaBadRequestException.class)
                .hasMessage("id must be a non-empty string");
    }

    @Test
    void otherInvisibleCharactersAreEncoded() {
        assertThat(PathSegment.encode("\ufeff", "id")).isEqualTo("%EF%BB%BF");
        assertThat(PathSegment.encode("\u200b", "id")).isEqualTo("%E2%80%8B");
        assertThat(PathSegment.encode("\u180e", "id")).isEqualTo("%E1%A0%8E");
        assertThat(PathSegment.encode(" x\u0085", "id")).isEqualTo("%20x%C2%85");
    }

    @Test
    void plainIdsAreUnchanged() {
        Process process = process();
        process.connectPty("my-pty_1.0~x").disconnect();
        process.getSessionCommandLogs("sess-1", "3f2c9a1e-0b7d-4a43-9f0e-1c2d3e4f5a6b", chunk -> { }, chunk -> { });

        assertThat(requests).containsExactly(
                PREFIX + "process/pty/my-pty_1.0~x/connect",
                PREFIX + "process/session/sess-1/command/3f2c9a1e-0b7d-4a43-9f0e-1c2d3e4f5a6b/logs?follow=true");
    }
}
