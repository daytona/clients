// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import com.fasterxml.jackson.databind.ObjectMapper;
import io.daytona.sdk.model.*;
import io.daytona.sdk.exception.DaytonaException;
import io.daytona.toolbox.client.api.ProcessApi;
import io.daytona.toolbox.client.model.CodeRunRequest;
import io.daytona.toolbox.client.model.CodeRunResponse;
import io.daytona.toolbox.client.model.CreateSessionRequest;
import io.daytona.toolbox.client.model.ExecuteRequest;
import io.daytona.toolbox.client.model.PtyCreateRequest;
import io.daytona.toolbox.client.model.PtyCreateResponse;
import io.daytona.toolbox.client.model.PtyListResponse;
import io.daytona.toolbox.client.model.PtyResizeRequest;
import io.daytona.toolbox.client.model.PtySessionInfo;
import io.daytona.toolbox.client.model.SessionSendInputRequest;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.WebSocket;
import okhttp3.WebSocketListener;

import java.io.ByteArrayOutputStream;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Base64;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.atomic.AtomicReference;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.function.Consumer;

/**
 * Process and session execution interface for a Sandbox.
 *
 * <p>Supports single-command execution, code execution, long-running sessions, and PTY terminal
 * sessions.
 */
public class Process {
    private static final int LOG_STREAM_NONE = 0;
    private static final int LOG_STREAM_STDOUT = 1;
    private static final int LOG_STREAM_STDERR = 2;
    private static final byte STDOUT_PREFIX_BYTE = 0x01;
    private static final byte STDERR_PREFIX_BYTE = 0x02;
    private static final int PREFIX_REPEAT_COUNT = 3;
    private static final long PTY_CONNECTION_TIMEOUT_SECONDS = 10;
    private static final String PTY_ENVS_SUBPROTOCOL_PREFIX = "X-Daytona-Pty-Envs~";
    // Capability token advertised on PTY WebSocket connects so the daemon sends the
    // "exited" control message; clients that don't send it only get the close frame.
    private static final String PTY_EXIT_CONTROL_SUBPROTOCOL = "X-Daytona-Pty-Exit-Control";
    private static final ObjectMapper OBJECT_MAPPER = new ObjectMapper();

    private final ProcessApi processApi;
    private final java.util.function.Supplier<String> language;
    private final java.util.function.Supplier<io.daytona.toolbox.client.ApiClient> toolboxClient;
    private final java.util.function.Supplier<String> apiKey;

    Process(ProcessApi processApi, Sandbox sandbox) {
        this(processApi, sandbox::getLanguage, sandbox::getToolboxApiClient, sandbox::getApiKey);
    }

    Process(ProcessApi processApi, java.util.function.Supplier<String> language,
            java.util.function.Supplier<io.daytona.toolbox.client.ApiClient> toolboxClient,
            java.util.function.Supplier<String> apiKey) {
        this.processApi = processApi;
        this.language = language;
        this.toolboxClient = toolboxClient;
        this.apiKey = apiKey;
    }

    /**
     * Executes a shell command with default options.
     *
     * @param command command to execute
     * @return execution result
     * @throws DaytonaException if execution fails
     */
    public ExecuteResponse executeCommand(String command) {
        return executeCommand(command, null, null, null);
    }

    /**
     * Executes a shell command.
     *
     * <p>The command is run by the first available of zsh, bash or sh in the sandbox, which is zsh
     * in the default snapshots. Quote arguments that contain glob characters, for example
     * {@code pip install -e '.[test]'}, or wrap bash-specific scripts in {@code bash -c '...'}.
     *
     * <p>The call returns when the command finishes. To start a long-running process such as a
     * server, run it in the background with its output redirected, e.g.
     * {@code python3 -m http.server 8000 > server.log 2>&1 &}, or use a session command with
     * {@code runAsync} set. A background process that keeps the command's output open
     * ({@code cmd &} without a redirect) can block the call until that process exits.
     *
     * <p>Tools in the sandbox may report the host's CPU count and memory (for example {@code nproc}
     * or {@code Runtime.availableProcessors()}) rather than the sandbox's own limits. Size worker
     * pools from the sandbox's CPU and memory instead, e.g. {@code pytest -n 2} rather than
     * {@code pytest -n auto}.
     *
     * @param command command to execute
     * @param cwd working directory, or {@code null} to use sandbox default
     * @param env environment variables to set for the command
     * @param timeout timeout in seconds
     * @return execution result
     * @throws DaytonaException if execution fails
     */
    public ExecuteResponse executeCommand(String command, String cwd, Map<String, String> env, Integer timeout) {
        ExecuteRequest request = new ExecuteRequest().command(command);
        if (cwd != null) {
            request.cwd(cwd);
        }
        if (env != null) {
            request.envs(env);
        }
        if (timeout != null) {
            request.timeout(timeout);
        }
        io.daytona.toolbox.client.model.ExecuteResponse response = ExceptionMapper.callToolbox(() -> processApi.executeCommand(request));
        return toExecuteResponse(response);
    }

    /**
     * Executes source code using Sandbox language tooling.
     *
     * @param code source code to execute
     * @return execution result
     * @throws DaytonaException if execution fails
     */
    public ExecuteResponse codeRun(String code) {
        return codeRun(code, null, null, null);
    }

    public ExecuteResponse codeRun(String code, Map<String, String> env, Integer timeout) {
        return codeRun(code, null, env, timeout);
    }

    public ExecuteResponse codeRun(String code, List<String> argv, Map<String, String> env, Integer timeout) {
        CodeRunRequest request = new CodeRunRequest()
                .code(code == null ? "" : code)
                .language(language.get());
        if (argv != null && !argv.isEmpty()) {
            request.argv(argv);
        }
        if (env != null) {
            request.envs(env);
        }
        if (timeout != null) {
            request.timeout(timeout);
        }

        CodeRunResponse response = ExceptionMapper.callToolbox(() -> processApi.codeRun(request));
        return toExecuteResponse(response);
    }

    /**
     * Creates a persistent background session.
     *
     * @param sessionId unique session identifier
     * @throws DaytonaException if session creation fails
     */
    public void createSession(String sessionId) {
        PathSegment.encode(sessionId, "sessionId");
        ExceptionMapper.runToolbox(() -> processApi.createSession(new CreateSessionRequest().sessionId(sessionId)));
    }

    /**
     * Returns session metadata.
     *
     * @param sessionId session identifier
     * @return session metadata
     * @throws DaytonaException if retrieval fails
     */
    public Session getSession(String sessionId) {
        PathSegment.encode(sessionId, "sessionId");
        io.daytona.toolbox.client.model.Session session = ExceptionMapper.callToolbox(() -> processApi.getSession(sessionId));
        return toSession(session);
    }

    /**
     * Returns entrypoint session metadata.
     *
     * @return entrypoint session metadata
     * @throws DaytonaException if retrieval fails
     */
    public Session getEntrypointSession() {
        io.daytona.toolbox.client.model.Session session = ExceptionMapper.callToolbox(processApi::getEntrypointSession);
        return toSession(session);
    }

    /**
     * Executes a command in an existing session.
     *
     * @param sessionId session identifier
     * @param req execution request
     * @return command execution response
     * @throws DaytonaException if execution fails
     */
    public SessionExecuteResponse executeSessionCommand(String sessionId, SessionExecuteRequest req) {
        PathSegment.encode(sessionId, "sessionId");
        io.daytona.toolbox.client.model.SessionExecuteRequest request = new io.daytona.toolbox.client.model.SessionExecuteRequest()
                .command(req.getCommand())
                .runAsync(req.getRunAsync());
        io.daytona.toolbox.client.model.SessionExecuteResponse response = ExceptionMapper.callToolbox(() -> processApi.sessionExecuteCommand(sessionId, request));
        return toSessionExecuteResponse(response);
    }

    /**
     * Returns metadata for a command executed in a session.
     *
     * @param sessionId session identifier
     * @param commandId command identifier
     * @return command metadata
     * @throws DaytonaException if retrieval fails
     */
    public Command getSessionCommand(String sessionId, String commandId) {
        PathSegment.encode(sessionId, "sessionId");
        PathSegment.encode(commandId, "commandId");
        io.daytona.toolbox.client.model.Command command = ExceptionMapper.callToolbox(() -> processApi.getSessionCommand(sessionId, commandId));
        return new Command(command);
    }

    /**
     * Returns logs for a command executed in a session.
     *
     * @param sessionId session identifier
     * @param commandId command identifier
     * @return command logs
     * @throws DaytonaException if retrieval fails
     */
    public SessionCommandLogsResponse getSessionCommandLogs(String sessionId, String commandId) {
        PathSegment.encode(sessionId, "sessionId");
        PathSegment.encode(commandId, "commandId");
        return SessionCommandLogsResponse.from(ExceptionMapper.callToolbox(() -> processApi.getSessionCommandLogs(sessionId, commandId, null)));
    }

    /**
     * Streams logs for a command executed in a session via WebSocket.
     *
     * @param sessionId session identifier
     * @param commandId command identifier
     * @param onStdout callback for stdout chunks
     * @param onStderr callback for stderr chunks
     * @throws DaytonaException if streaming fails
     */
    public void getSessionCommandLogs(
            String sessionId,
            String commandId,
            Consumer<String> onStdout,
            Consumer<String> onStderr
    ) {
        getSessionCommandLogs(sessionId, commandId, onStdout, onStderr, 0);
    }

    void getSessionCommandLogs(String sessionId, String commandId,
            Consumer<String> onStdout, Consumer<String> onStderr, long timeoutMillis) {
        String sessionSegment = PathSegment.encode(sessionId, "sessionId");
        String commandSegment = PathSegment.encode(commandId, "commandId");
        String wsUrl = buildWsUrl(toolboxClient.get().getBasePath(),
                "/process/session/" + sessionSegment + "/command/" + commandSegment + "/logs?follow=true");
        streamDemuxedLogsViaWebSocket(wsUrl, onStdout, onStderr, timeoutMillis);
    }

    /**
     * Returns one-shot logs for the sandbox entrypoint session.
     *
     * @return entrypoint logs
     * @throws DaytonaException if retrieval fails
     */
    public SessionCommandLogsResponse getEntrypointLogs() {
        return SessionCommandLogsResponse.from(ExceptionMapper.callToolbox(() -> processApi.getEntrypointLogs(false)));
    }

    /**
     * Streams logs for the sandbox entrypoint session via WebSocket.
     *
     * @param onStdout callback for stdout chunks
     * @param onStderr callback for stderr chunks
     * @throws DaytonaException if streaming fails
     */
    public void getEntrypointLogs(Consumer<String> onStdout, Consumer<String> onStderr) {
        String wsUrl = buildWsUrl(toolboxClient.get().getBasePath(),
                "/process/session/entrypoint/logs?follow=true");
        streamDemuxedLogsViaWebSocket(wsUrl, onStdout, onStderr);
    }

    /**
     * Sends input data to a command executed in a session.
     *
     * @param sessionId session identifier
     * @param commandId command identifier
     * @param data input text to send
     * @throws DaytonaException if sending input fails
     */
    public void sendSessionCommandInput(String sessionId, String commandId, String data) {
        PathSegment.encode(sessionId, "sessionId");
        PathSegment.encode(commandId, "commandId");
        ExceptionMapper.runToolbox(() -> processApi.sendInput(
                sessionId,
                commandId,
                new SessionSendInputRequest().data(data)
        ));
    }

    /**
     * Deletes a session.
     *
     * @param sessionId session identifier
     * @throws DaytonaException if deletion fails
     */
    public void deleteSession(String sessionId) {
        PathSegment.encode(sessionId, "sessionId");
        ExceptionMapper.runToolbox(() -> processApi.deleteSession(sessionId));
    }

    /**
     * Lists all sessions in the Sandbox.
     *
     * @return session list
     * @throws DaytonaException if listing fails
     */
    public List<Session> listSessions() {
        List<io.daytona.toolbox.client.model.Session> sessions = ExceptionMapper.callToolbox(processApi::listSessions);
        List<Session> output = new ArrayList<Session>();
        if (sessions != null) {
            for (io.daytona.toolbox.client.model.Session session : sessions) {
                output.add(toSession(session));
            }
        }
        return output;
    }

    /**
     * Creates a PTY terminal session.
     *
     * @param options PTY options, or {@code null} to use defaults
     * @return PTY handle for streaming I/O and lifecycle operations
     * @throws DaytonaException if PTY session creation fails
     */
    public PtyHandle createPty(PtyCreateOptions options) {
        PtyCreateOptions createOptions = options == null ? new PtyCreateOptions() : options;
        String id = createOptions.getId();
        if (id == null || id.isEmpty()) {
            // Generate a client-side id when none is provided (preserves the
            // legacy server-generated/default id flow).
            id = "pty-" + UUID.randomUUID();
        }
        PathSegment.encode(id, "id");

        String wsUrl = buildPtyCreateConnectUrl(
                toolboxClient.get().getBasePath(),
                id,
                createOptions.getCols(),
                createOptions.getRows(),
                createOptions.getCwd()
        );
        Request.Builder requestBuilder = new Request.Builder()
                .url(wsUrl)
                .addHeader("Authorization", "Bearer " + apiKey.get());

        // Advertise the exit-control capability and pass envs as WebSocket subprotocol
        // tokens (kept uniform across SDKs and the daemon, out of the URL/logs). okhttp
        // has no client-side subprotocol API, so set them via Sec-WebSocket-Protocol.
        List<String> subprotocols = new ArrayList<>();
        subprotocols.add(PTY_EXIT_CONTROL_SUBPROTOCOL);
        Map<String, String> envs = createOptions.getEnvs();
        if (envs != null && !envs.isEmpty()) {
            subprotocols.add(PTY_ENVS_SUBPROTOCOL_PREFIX + encodePtyEnvs(envs));
        }
        requestBuilder.addHeader("Sec-WebSocket-Protocol", String.join(", ", subprotocols));
        Request wsRequest = requestBuilder.build();

        PtyHandle handle = new PtyHandle(
                toolboxClient.get().getHttpClient(),
                wsRequest,
                id,
                this::resizePtySession,
                this::killPtySession,
                createOptions.getOnData()
        );
        // The WebSocket connects asynchronously and the daemon registers the
        // session on connect, so wait for the connection before returning (other
        // SDKs do the same) — otherwise an immediate listPtySessions() races it.
        // Close the socket if the handshake never completes so a failed create
        // does not leak the underlying WebSocket connection.
        try {
            handle.waitForConnection(PTY_CONNECTION_TIMEOUT_SECONDS);
        } catch (RuntimeException e) {
            handle.disconnect();
            throw e;
        }
        return handle;
    }

    /**
     * Connects to an existing PTY terminal session.
     *
     * @param sessionId PTY session identifier
     * @return PTY handle for streaming I/O and lifecycle operations
     * @throws DaytonaException if websocket connection setup fails
     */
    public PtyHandle connectPty(String sessionId) {
        return connectPty(sessionId, null);
    }

    /**
     * Connects to an existing PTY terminal session.
     *
     * @param sessionId PTY session identifier
     * @param options PTY options, used for data callback configuration
     * @return PTY handle for streaming I/O and lifecycle operations
     * @throws DaytonaException if websocket connection setup fails
     */
    public PtyHandle connectPty(String sessionId, PtyCreateOptions options) {
        PtyCreateOptions connectOptions = options == null ? new PtyCreateOptions() : options;
        String wsUrl = buildPtyWebSocketUrl(toolboxClient.get().getBasePath(), sessionId);
        Request wsRequest = new Request.Builder()
                .url(wsUrl)
                .addHeader("Authorization", "Bearer " + apiKey.get())
                .addHeader("Sec-WebSocket-Protocol", PTY_EXIT_CONTROL_SUBPROTOCOL)
                .build();

        PtyHandle handle = new PtyHandle(
                toolboxClient.get().getHttpClient(),
                wsRequest,
                sessionId,
                this::resizePtySession,
                this::killPtySession,
                connectOptions.getOnData()
        );
        try {
            handle.waitForConnection(PTY_CONNECTION_TIMEOUT_SECONDS);
        } catch (RuntimeException e) {
            handle.disconnect();
            throw e;
        }
        return handle;
    }

    /**
     * Lists PTY sessions in the Sandbox.
     *
     * @return PTY session information list
     * @throws DaytonaException if listing fails
     */
    public List<PtySessionInfo> listPtySessions() {
        PtyListResponse response = ExceptionMapper.callToolbox(processApi::listPtySessions);
        return response == null || response.getSessions() == null
                ? new ArrayList<PtySessionInfo>()
                : response.getSessions();
    }

    /**
     * Returns PTY session information.
     *
     * @param sessionId PTY session identifier
     * @return PTY session information
     * @throws DaytonaException if retrieval fails
     */
    public PtySessionInfo getPtySessionInfo(String sessionId) {
        PathSegment.encode(sessionId, "sessionId");
        return ExceptionMapper.callToolbox(() -> processApi.getPtySession(sessionId));
    }

    /**
     * Resizes an active PTY session.
     *
     * @param sessionId PTY session identifier
     * @param cols terminal width in columns
     * @param rows terminal height in rows
     * @throws DaytonaException if resize fails
     */
    public void resizePtySession(String sessionId, int cols, int rows) {
        PathSegment.encode(sessionId, "sessionId");
        ExceptionMapper.callToolbox(() -> processApi.resizePtySession(
                sessionId,
                new PtyResizeRequest().cols(cols).rows(rows)
        ));
    }

    /**
     * Terminates a PTY session.
     *
     * @param sessionId PTY session identifier
     * @throws DaytonaException if termination fails
     */
    public void killPtySession(String sessionId) {
        PathSegment.encode(sessionId, "sessionId");
        ExceptionMapper.callToolbox(() -> processApi.deletePtySession(sessionId));
    }

    private String buildPtyWebSocketUrl(String toolboxBaseUrl, String sessionId) {
        String sessionSegment = PathSegment.encode(sessionId, "sessionId");
        if (toolboxBaseUrl == null || toolboxBaseUrl.isEmpty()) {
            throw new DaytonaException("Toolbox base URL is not available");
        }
        String wsBase = toolboxBaseUrl
                .replaceFirst("^https://", "wss://")
                .replaceFirst("^http://", "ws://");
        return wsBase + "/process/pty/" + sessionSegment + "/connect";
    }

    private String buildPtyCreateConnectUrl(String toolboxBaseUrl, String id, int cols, int rows, String cwd) {
        if (toolboxBaseUrl == null || toolboxBaseUrl.isEmpty()) {
            throw new DaytonaException("Toolbox base URL is not available");
        }
        String wsBase = toolboxBaseUrl
                .replaceFirst("^https://", "wss://")
                .replaceFirst("^http://", "ws://");
        // URL-encode user-provided values so reserved characters don't corrupt the
        // request; cols/rows are ints and safe to inline.
        StringBuilder url = new StringBuilder(wsBase)
                .append("/process/pty/create-connect?id=")
                .append(URLEncoder.encode(id, StandardCharsets.UTF_8))
                .append("&cols=").append(cols)
                .append("&rows=").append(rows);
        if (cwd != null && !cwd.isEmpty()) {
            url.append("&cwd=").append(URLEncoder.encode(cwd, StandardCharsets.UTF_8));
        }
        return url.toString();
    }

    private String encodePtyEnvs(Map<String, String> envs) {
        try {
            byte[] json = OBJECT_MAPPER.writeValueAsBytes(envs);
            return Base64.getUrlEncoder().withoutPadding().encodeToString(json);
        } catch (com.fasterxml.jackson.core.JsonProcessingException e) {
            throw new DaytonaException("Failed to serialize PTY environment variables", e);
        }
    }

    private void streamDemuxedLogsViaWebSocket(String wsUrl, Consumer<String> onStdout, Consumer<String> onStderr) {
        streamDemuxedLogsViaWebSocket(wsUrl, onStdout, onStderr, 0);
    }

    private void streamDemuxedLogsViaWebSocket(String wsUrl, Consumer<String> onStdout, Consumer<String> onStderr, long timeoutMillis) {
        Request wsRequest = new Request.Builder()
                .url(wsUrl)
                .addHeader("Authorization", "Bearer " + apiKey.get())
                .build();

        final CountDownLatch doneLatch = new CountDownLatch(1);
        final AtomicReference<RuntimeException> failure = new AtomicReference<>(null);

        final java.util.concurrent.atomic.AtomicBoolean active = new java.util.concurrent.atomic.AtomicBoolean(true);
        WebSocket socket = toolboxClient.get().getHttpClient().newWebSocket(wsRequest, new WebSocketListener() {
            final ByteArrayOutputStream stdoutBuf = new ByteArrayOutputStream();
            final ByteArrayOutputStream stderrBuf = new ByteArrayOutputStream();
            final ByteArrayOutputStream markerBuf = new ByteArrayOutputStream();
            int streamState = LOG_STREAM_NONE;
            byte markerByte = 0;
            int markerCount = 0;

            @Override
            public void onMessage(WebSocket webSocket, okio.ByteString bytes) {
                demux(bytes.toByteArray());
            }

            @Override
            public void onMessage(WebSocket webSocket, String text) {
                demux(text.getBytes(StandardCharsets.UTF_8));
            }

            @Override
            public void onClosing(WebSocket webSocket, int code, String reason) {
                flush();
                webSocket.close(1000, null);
                doneLatch.countDown();
            }

            @Override
            public void onClosed(WebSocket webSocket, int code, String reason) {
                flush();
                doneLatch.countDown();
            }

            @Override
            public void onFailure(WebSocket webSocket, Throwable t, Response response) {
                flush();
                String msg = ApiSuppliedUrl.websocketFailureMessage(response,
                        (t == null || t.getMessage() == null || t.getMessage().isEmpty())
                                ? "WebSocket failure" : t.getMessage());
                failure.compareAndSet(null, new DaytonaException(
                        ApiSuppliedUrl.websocketRedirectStatus(response), "Log streaming failed: " + msg, t));
                doneLatch.countDown();
            }

            private void demux(byte[] data) {
                for (byte value : data) {
                    if (value == STDOUT_PREFIX_BYTE || value == STDERR_PREFIX_BYTE) {
                        if (markerCount == 0) {
                            markerByte = value;
                            markerCount = 1;
                            markerBuf.write(value);
                        } else if (markerByte == value) {
                            markerCount++;
                            markerBuf.write(value);
                        } else {
                            drainMarker();
                            markerBuf.write(value);
                            markerByte = value;
                            markerCount = 1;
                        }
                        if (markerCount >= PREFIX_REPEAT_COUNT) {
                            emitBuffer(stdoutBuf, onStdout);
                            emitBuffer(stderrBuf, onStderr);
                            markerBuf.reset();
                            markerCount = 0;
                            streamState = markerByte == STDOUT_PREFIX_BYTE ? LOG_STREAM_STDOUT : LOG_STREAM_STDERR;
                        }
                        continue;
                    }
                    drainMarker();
                    markerCount = 0;
                    appendToStream(value);
                }
            }

            private void drainMarker() {
                if (markerBuf.size() == 0) return;
                for (byte b : markerBuf.toByteArray()) {
                    appendToStream(b);
                }
                markerBuf.reset();
            }

            private void appendToStream(byte value) {
                if (streamState == LOG_STREAM_STDOUT) stdoutBuf.write(value);
                else if (streamState == LOG_STREAM_STDERR) stderrBuf.write(value);
            }

            private void flush() {
                drainMarker();
                emitBuffer(stdoutBuf, onStdout);
                emitBuffer(stderrBuf, onStderr);
            }

            private void emitBuffer(ByteArrayOutputStream buf, Consumer<String> consumer) {
                if (buf.size() == 0) return;
                try {
                    if (active.get() && consumer != null) {
                        consumer.accept(new String(buf.toByteArray(), StandardCharsets.UTF_8));
                    }
                } catch (RuntimeException e) {
                    active.set(false);
                    failure.compareAndSet(null, e);
                    doneLatch.countDown();
                } finally {
                    buf.reset();
                }
            }
        });

        try {
            if (timeoutMillis > 0) {
                if (!doneLatch.await(timeoutMillis, java.util.concurrent.TimeUnit.MILLISECONDS)) {
                    throw new io.daytona.sdk.exception.DaytonaTimeoutException("Session log stream exceeded its timeout");
                }
            } else doneLatch.await();
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            if (timeoutMillis == 0) throw new DaytonaException("Interrupted while streaming logs", e);
            throw new io.daytona.sdk.exception.DaytonaTimeoutException("Interrupted while streaming logs", e);
        } finally {
            active.set(false);
            socket.cancel();
        }
        RuntimeException ex = failure.get();
        if (ex != null) throw ex;
    }

    private String buildWsUrl(String basePath, String path) {
        if (basePath == null || basePath.isEmpty()) {
            throw new DaytonaException("Toolbox base URL is not available");
        }
        String wsBase = basePath
                .replaceFirst("^https://", "wss://")
                .replaceFirst("^http://", "ws://");
        return wsBase + path;
    }

    private ExecuteResponse toExecuteResponse(io.daytona.toolbox.client.model.ExecuteResponse source) {
        return new ExecuteResponse(source);
    }

    private ExecuteResponse toExecuteResponse(CodeRunResponse source) {
        return new ExecuteResponse(source);
    }

    private Session toSession(io.daytona.toolbox.client.model.Session source) {
        return new Session(source);
    }

    private SessionExecuteResponse toSessionExecuteResponse(io.daytona.toolbox.client.model.SessionExecuteResponse source) {
        return new SessionExecuteResponse(source);
    }
}
