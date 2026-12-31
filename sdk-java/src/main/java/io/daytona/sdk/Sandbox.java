// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import com.fasterxml.jackson.databind.JsonNode;
import io.daytona.api.client.api.SandboxApi;
import io.daytona.api.client.model.BuildInfo;
import io.daytona.api.client.model.GpuType;
import io.daytona.api.client.model.SandboxClass;
import io.daytona.api.client.model.SandboxDesiredState;
import io.daytona.api.client.model.CreateSandboxSnapshot;
import io.daytona.api.client.model.ForkSandbox;
import io.daytona.analytics.api.client.model.ModelsMetricPoint;
import io.daytona.api.client.model.MetricDataPoint;
import io.daytona.api.client.model.MetricSeries;
import io.daytona.api.client.model.MetricsResponse;
import io.daytona.api.client.model.SandboxLabels;
import io.daytona.api.client.model.SandboxListItem;
import io.daytona.api.client.model.SandboxVolume;
import io.daytona.api.client.model.ToolboxProxyUrl;
import io.daytona.api.client.model.UpdateSandboxNetworkSettings;
import io.daytona.api.client.model.UpdateSandboxSecrets;
import io.daytona.sdk.exception.DaytonaAuthenticationException;
import io.daytona.sdk.exception.DaytonaException;
import io.daytona.sdk.exception.DaytonaNotFoundException;
import io.daytona.sdk.exception.DaytonaQueueTimeoutException;
import io.daytona.sdk.exception.DaytonaRateLimitException;
import io.daytona.sdk.exception.DaytonaSpotEvictedException;
import io.daytona.sdk.exception.DaytonaTimeoutException;
import io.daytona.sdk.internal.EventDispatcher;
import io.daytona.sdk.internal.EventSubscriptionManager;
import io.daytona.sdk.model.SandboxMetrics;
import io.daytona.toolbox.client.api.SystemApi;
import io.daytona.toolbox.client.model.SystemMetrics;

import java.math.BigDecimal;
import java.time.OffsetDateTime;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.TreeMap;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.ThreadLocalRandom;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.DoubleSupplier;

/**
 * Represents a Daytona Sandbox instance.
 *
 * <p>Exposes lifecycle controls and operation facades for process execution, file-system access,
 * and Git. While a lifecycle call waits for a state change it subscribes to this Sandbox's
 * state events over WebSocket (connecting on first use) with polling as a safety net, or
 * observes the state by polling only when the deprecated polling mode is enabled.
 */
public class Sandbox {
    private final SandboxNodes nodes = new SandboxNodes(this);
    private int nodeCount = 1;
    private Integer topologyGeneration;
    private boolean degraded;

    /** Rank-ordered nodes, including the head at rank zero. */
    public SandboxNodes getNodes() { return nodes; }
    /** Number of nodes reported by the last refresh. */
    public int getNodeCount() { return nodeCount; }
    /** Current topology generation, or null when elasticity is unavailable. */
    public Integer getTopologyGeneration() { return topologyGeneration; }
    /** Whether the API reports a degraded gang. */
    public boolean isDegraded() { return degraded; }
    SandboxApi nodeSandboxApi() { return sandboxApi; }
    void applyNodeResponse(io.daytona.api.client.model.Sandbox data) { populateFromDTO(data); }
    private static final Map<String, String> SANDBOX_METRIC_FIELD_BY_NAME = Map.of(
            "daytona.sandbox.cpu.utilization", "cpuUsedPct",
            "daytona.sandbox.cpu.limit", "cpuCount",
            "daytona.sandbox.memory.usage", "memUsed",
            "daytona.sandbox.memory.limit", "memTotal",
            "daytona.sandbox.memory.cache", "memCache",
            "daytona.sandbox.filesystem.usage", "diskUsed",
            "daytona.sandbox.filesystem.total", "diskTotal");

    private static final List<String> SANDBOX_METRIC_NAMES =
            List.copyOf(SANDBOX_METRIC_FIELD_BY_NAME.keySet());

    private static final long POLL_ONLY_INTERVAL_MILLIS = 250;
    // State events drive waits; polling is only a safety net, so keep it sparse while events flow.
    private static final long EVENT_BACKED_POLL_INTERVAL_MILLIS = 5000;
    // Subscribed but no events arrive (connection down, or the subscription rejected by the server, including
    // past its per-socket limit): start at 1 s and back off, so thousands of such waits do not exhaust the request budget.
    static final long FALLBACK_POLL_INTERVAL_MILLIS = 1000;
    static final double FALLBACK_POLL_GROWTH = 1.5;
    static final long FALLBACK_POLL_MAX_INTERVAL_MILLIS = 10_000;
    // The longest Retry-After a retryable poll error honours.
    static final long MAX_RETRY_AFTER_MILLIS = 60_000;
    // Spreads the polls of concurrent waits apart.
    private static final double POLL_JITTER = 0.2;
    private static final String SANDBOX_STATE_UPDATED_EVENT = "sandbox.state.updated";
    private static final Set<String> STARTED_STATES = Collections.singleton("started");
    private static final Set<String> STOPPED_STATES = new HashSet<>(Arrays.asList("stopped", "destroyed"));
    private static final Set<String> DESTROYED_STATES = Collections.singleton("destroyed");
    private static final Set<String> PAUSED_STATES = Collections.singleton("paused");
    private static final Set<String> ERROR_STATES = new HashSet<>(Arrays.asList("error", "build_failed"));
    private static final Set<String> RESIZE_TARGET_STATES;
    private static final Set<String> SNAPSHOT_TARGET_STATES;
    private static final Set<String> PAUSE_TARGET_STATES;
    static {
        Set<String> allStates = new HashSet<>();
        for (io.daytona.api.client.model.SandboxState s : io.daytona.api.client.model.SandboxState.values()) {
            allStates.add(s.getValue());
        }
        allStates.removeAll(ERROR_STATES);

        Set<String> resizeStates = new HashSet<>(allStates);
        resizeStates.remove("resizing");
        RESIZE_TARGET_STATES = Collections.unmodifiableSet(resizeStates);

        Set<String> snapshotStates = new HashSet<>(allStates);
        snapshotStates.remove("snapshotting");
        SNAPSHOT_TARGET_STATES = Collections.unmodifiableSet(snapshotStates);

        Set<String> pauseStates = new HashSet<>(allStates);
        pauseStates.remove("pausing");
        PAUSE_TARGET_STATES = Collections.unmodifiableSet(pauseStates);
    }

    private static final ScheduledExecutorService POLL_SCHEDULER = Executors.newScheduledThreadPool(2, r -> {
        Thread t = new Thread(r, "daytona-sandbox-poller");
        t.setDaemon(true);
        return t;
    });

    // Unbounded cached pool for blocking HTTP refreshes — prevents starvation
    // on the fixed-size POLL_SCHEDULER when 3+ sandboxes poll concurrently.
    private static final ExecutorService REFRESH_EXECUTOR = Executors.newCachedThreadPool(r -> {
        Thread t = new Thread(r, "daytona-sandbox-refresh");
        t.setDaemon(true);
        return t;
    });

    private final SandboxApi sandboxApi;
    private final DaytonaConfig config;
    private final io.daytona.toolbox.client.ApiClient toolboxApiClient;
    private final io.daytona.toolbox.client.api.InfoApi infoApi;
    private final io.daytona.toolbox.client.api.ServerApi serverApi;
    private final SystemApi systemApi;
    private final String apiKey;
    private final java.util.function.Supplier<String> analyticsApiUrlProvider;
    private final EventSubscriptionManager subscriptionManager;
    private final CopyOnWriteArrayList<StateWaiter> stateWaiters = new CopyOnWriteArrayList<>();
    // Counts state events seen for this sandbox, so a wait can tell whether one raced its operation's response.
    private final AtomicLong stateEventCount = new AtomicLong();
    // Package-private test seams, null in production: a fixed jitter source for the waits' cadences, and
    // a hook that sees every poll delay a cadence decides and returns the delay actually scheduled.
    DoubleSupplier pollJitter;
    PollScheduleHook pollScheduleHook;
    // Pollers of the waits on this sandbox, woken to read at once when its subscription is rejected.
    private final Set<Poller> activePollers = ConcurrentHashMap.newKeySet();

    // Fields shared by both io.daytona.api.client.model.Sandbox and SandboxListItem.
    private String id;
    private String name;
    private String organizationId;
    private String snapshot;
    private String user;
    private Map<String, String> labels;
    private Boolean isPublic;
    private String target;
    private int cpu;
    private int gpu;
    private boolean spot;
    private String spotEvictedAt;
    private String queueTimedOutAt;
    private int memory;
    private int disk;
    private volatile String state;
    private String errorReason;
    private Boolean recoverable;
    private String backupState;
    private Integer autoStopInterval;
    private Integer autoPauseInterval;
    private Integer autoArchiveInterval;
    private Integer autoDeleteInterval;
    private String createdAt;
    private String updatedAt;
    private String lastActivityAt;
    private String autoDestroyAt;
    private Integer queueTimeout;
    private String toolboxProxyUrl;
    private SandboxClass sandboxClass;
    private String warmPoolId;
    private GpuType gpuType;
    private SandboxDesiredState desiredState;
    private String daemonVersion;
    private String signingKey = null;
    private long signingKeyFetchedAt = 0;

    // Fields only present on the full Sandbox DTO; not populated by Daytona.list() —
    // call refreshData() on each item to populate.
    private Map<String, String> env;
    private Boolean networkBlockAll;
    private Boolean kvm;
    private String networkAllowList;
    private String domainAllowList;
    private String outboundProxyUrl;
    private List<SandboxVolume> volumes;
    private BuildInfo buildInfo;
    private String backupCreatedAt;
    private String otelEndpointOverride;

    /** Process execution interface for this Sandbox. */
    public final Process process;
    /** File-system operations interface for this Sandbox. */
    public final FileSystem fs;
    /** Git operations interface for this Sandbox. */
    public final Git git;
    /** Computer use (desktop automation) interface for this Sandbox. */
    public final ComputerUse computerUse;
    /** Stateful code interpreter for this Sandbox (Python). */
    public final CodeInterpreter codeInterpreter;

    Sandbox(SandboxApi sandboxApi, DaytonaConfig config, io.daytona.api.client.model.Sandbox data,
            java.util.function.Supplier<String> analyticsApiUrlProvider,
            EventSubscriptionManager subscriptionManager) {
        this.sandboxApi = sandboxApi;
        this.config = config;
        this.apiKey = config.getApiKey();
        this.analyticsApiUrlProvider = analyticsApiUrlProvider;
        this.subscriptionManager = subscriptionManager;
        populateFromDTO(data);
        this.toolboxApiClient = buildToolboxApiClient(sandboxApi, config);
        this.infoApi = new io.daytona.toolbox.client.api.InfoApi(toolboxApiClient);
        this.serverApi = new io.daytona.toolbox.client.api.ServerApi(toolboxApiClient);
        this.systemApi = new SystemApi(toolboxApiClient);
        this.process = new Process(new io.daytona.toolbox.client.api.ProcessApi(toolboxApiClient), this);
        this.fs = new FileSystem(new io.daytona.toolbox.client.api.FileSystemApi(toolboxApiClient));
        this.git = new Git(new io.daytona.toolbox.client.api.GitApi(toolboxApiClient));
        this.computerUse = new ComputerUse(new io.daytona.toolbox.client.api.ComputerUseApi(toolboxApiClient));
        this.codeInterpreter = new CodeInterpreter(new io.daytona.toolbox.client.api.InterpreterApi(toolboxApiClient), this);
        nodes.update(data);
    }

    Sandbox(SandboxApi sandboxApi, DaytonaConfig config, SandboxListItem data,
            java.util.function.Supplier<String> analyticsApiUrlProvider,
            EventSubscriptionManager subscriptionManager) {
        this.sandboxApi = sandboxApi;
        this.config = config;
        this.apiKey = config.getApiKey();
        this.analyticsApiUrlProvider = analyticsApiUrlProvider;
        this.subscriptionManager = subscriptionManager;
        populateFromDTO(data);
        this.toolboxApiClient = buildToolboxApiClient(sandboxApi, config);
        this.infoApi = new io.daytona.toolbox.client.api.InfoApi(toolboxApiClient);
        this.serverApi = new io.daytona.toolbox.client.api.ServerApi(toolboxApiClient);
        this.systemApi = new SystemApi(toolboxApiClient);
        this.process = new Process(new io.daytona.toolbox.client.api.ProcessApi(toolboxApiClient), this);
        this.fs = new FileSystem(new io.daytona.toolbox.client.api.FileSystemApi(toolboxApiClient));
        this.git = new Git(new io.daytona.toolbox.client.api.GitApi(toolboxApiClient));
        this.computerUse = new ComputerUse(new io.daytona.toolbox.client.api.ComputerUseApi(toolboxApiClient));
        this.codeInterpreter = new CodeInterpreter(new io.daytona.toolbox.client.api.InterpreterApi(toolboxApiClient), this);
        nodes.update(null);
    }

    /**
     * Builds the toolbox HTTP client, resolving the proxy URL if missing and attaching auth + SDK headers.
     * Requires {@code this.id} and {@code this.toolboxProxyUrl} to be populated.
     */
    private io.daytona.toolbox.client.ApiClient buildToolboxApiClient(SandboxApi sandboxApi, DaytonaConfig config) {
        String proxyBase = this.toolboxProxyUrl;
        if (proxyBase == null || proxyBase.isEmpty()) {
            ToolboxProxyUrl proxy = ExceptionMapper.callMain(() -> sandboxApi.getToolboxProxyUrl(this.id, null));
            proxyBase = proxy == null ? "" : proxy.getUrl();
            // Keep the resolved proxy URL so signed file URLs (downloadUrl/uploadUrl) use it too.
            this.toolboxProxyUrl = proxyBase;
        }

        String toolboxBase = trimTrailingSlash(proxyBase) + "/" + this.id;
        io.daytona.toolbox.client.ApiClient client =
                new ApiSuppliedUrl.ToolboxApiClient(this::getToolboxProxyUrl, config.getApiUrl());
        client.setBasePath(toolboxBase);
        String sdkVersion = Daytona.class.getPackage().getImplementationVersion();
        if (sdkVersion == null) sdkVersion = "dev";
        client.addDefaultHeader("Authorization", "Bearer " + config.getApiKey());
        client.addDefaultHeader("X-Daytona-Source", "sdk-java");
        client.addDefaultHeader("X-Daytona-SDK-Version", sdkVersion);
        client.setUserAgent("sdk-java/" + sdkVersion);
        return client;
    }

    /**
     * Creates an LSP server instance for the specified language and project.
     *
     * @param languageId language server to start (e.g. "typescript", "python", "go")
     * @param pathToProject absolute path to the project root inside the sandbox
     * @return a new {@link LspServer} configured for the given language
     */
    public LspServer createLspServer(String languageId, String pathToProject) {
        return new LspServer(new io.daytona.toolbox.client.api.LspApi(toolboxApiClient));
    }

    String getLanguage() {
        String lang = "python";
        if (labels != null && labels.containsKey(Daytona.CODE_TOOLBOX_LANGUAGE_LABEL)) {
            lang = labels.get(Daytona.CODE_TOOLBOX_LANGUAGE_LABEL);
        }
        return lang;
    }

    /**
     * Starts this Sandbox with the default timeout of 60 seconds.
     *
     * <p>Resuming a Windows or Linux VM Sandbox can take minutes. Use {@link #start(long)}
     * to allow more time than the default.
     *
     * @throws DaytonaException if the Sandbox fails to start
     */
    public void start() {
        start(60);
    }

    /**
     * Starts this Sandbox and waits for readiness.
     *
     * <p>Resuming a Windows or Linux VM Sandbox can take minutes, longer than the default
     * timeout of 60 seconds. Pass a longer timeout for VM Sandboxes.
     *
     * <p>Example usage:
     * <pre>{@code
     * sandbox.start(300); // VM Sandboxes can take minutes to resume
     * }</pre>
     *
     * @param timeoutSeconds maximum seconds to wait; {@code 0} disables timeout
     * @throws DaytonaException if start fails or times out
     */
    public void start(long timeoutSeconds) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        long startTime = System.currentTimeMillis();
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.startSandbox(id, null));
        if (response != null) {
            populateFromDTO(response);
        }
        long elapsed = (System.currentTimeMillis() - startTime) / 1000;
        long remaining = timeoutSeconds > 0 ? Math.max(1, timeoutSeconds - elapsed) : 0;
        waitUntilStarted(remaining);
    }

    /**
     * Stops this Sandbox with default timeout.
     *
     * @throws DaytonaException if the Sandbox fails to stop
     */
    public void stop() {
        stop(60);
    }

    /**
     * Stops this Sandbox and waits until fully stopped.
     *
     * @param timeoutSeconds maximum seconds to wait; {@code 0} disables timeout
     * @throws DaytonaException if stop fails or times out
     */
    public void stop(long timeoutSeconds) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        long startTime = System.currentTimeMillis();
        PreparedStateWait prepared = prepareStateWait();
        try {
            io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.stopSandbox(id, null, null));
            prepared.setFreshState(applyOperationResponse(response));
            long elapsed = (System.currentTimeMillis() - startTime) / 1000;
            long remaining = timeoutSeconds > 0 ? Math.max(1, timeoutSeconds - elapsed) : 0;
            if (!STOPPED_STATES.contains(state)) {
                waitForState(STOPPED_STATES, ERROR_STATES, remaining, true, prepared);
            }
        } finally {
            prepared.release();
        }
    }

    /**
     * Waits until Sandbox reaches {@code stopped} (or {@code destroyed}) state.
     *
     * @param timeoutSeconds maximum seconds to wait; {@code 0} disables timeout
     * @throws DaytonaException if timeout is invalid, state becomes error, or timeout expires
     */
    public void waitUntilStopped(long timeoutSeconds) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        if (STOPPED_STATES.contains(state)) {
            return;
        }
        waitForState(STOPPED_STATES, ERROR_STATES, timeoutSeconds, true);
    }

    /**
     * Requests deletion of this Sandbox and returns without waiting for it to be destroyed.
     *
     * <p>Returns as soon as the deletion request is accepted, so the Sandbox can still be
     * returned by {@code get} and {@code list} for a short time. Use {@link #delete(long, boolean)}
     * with {@code wait=true} to block until the Sandbox reaches the {@code destroyed} state.
     *
     * @throws DaytonaException if the delete API call fails
     */
    public void delete() {
        delete(60);
    }

    /**
     * Requests deletion of this Sandbox and returns without waiting for it to be destroyed.
     *
     * <p>Returns as soon as the deletion request is accepted. Use
     * {@link #delete(long, boolean)} with {@code wait=true} to block until destroyed.
     *
     * @param timeoutSeconds timeout for the HTTP request (and for waiting when
     *                       {@code wait} is true in {@link #delete(long, boolean)})
     * @throws DaytonaException if the delete API call fails
     */
    public void delete(long timeoutSeconds) {
        delete(timeoutSeconds, false);
    }

    /**
     * Deletes this Sandbox, optionally waiting for it to reach the {@code destroyed} state.
     *
     * @param timeoutSeconds maximum seconds to wait when {@code wait} is true;
     *                       {@code 0} disables timeout. Ignored when {@code wait} is false.
     * @param wait if {@code true}, block until the Sandbox is destroyed
     * @throws DaytonaException if deletion fails or times out
     */
    public void delete(long timeoutSeconds, boolean wait) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        if (!wait) {
            ExceptionMapper.callMain(() -> sandboxApi.deleteSandbox(id, null));
            return;
        }

        long startTime = System.currentTimeMillis();
        PreparedStateWait prepared = prepareStateWait();
        try {
            io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.deleteSandbox(id, null));
            if (response != null && response.getState() != null) {
                populateFromDTO(response);
                prepared.setFreshState(true);
            } else {
                prepared.setFreshState(refreshDataSafe());
            }
            if (!"destroyed".equalsIgnoreCase(state)) {
                long elapsed = (System.currentTimeMillis() - startTime) / 1000;
                long remaining = timeoutSeconds > 0 ? Math.max(1, timeoutSeconds - elapsed) : 0;
                waitForState(DESTROYED_STATES, ERROR_STATES, remaining, true, prepared);
            }
        } finally {
            prepared.release();
        }
    }

    /**
     * Replaces Sandbox labels.
     *
     * @param labels label map to apply
     * @return updated labels
     * @throws DaytonaException if label update fails
     */
    public Map<String, String> setLabels(Map<String, String> labels) {
        SandboxLabels response = ExceptionMapper.callMain(
                () -> sandboxApi.replaceLabels(id, new SandboxLabels().labels(labels), null));
        if (response != null && response.getLabels() != null) {
            this.labels = response.getLabels();
        } else {
            refreshData();
        }
        return this.labels;
    }

    /**
     * Sets whether the Sandbox's preview URLs are publicly accessible.
     *
     * <p>When public, preview URLs can be opened without a preview token or API key. When private,
     * every preview request must authenticate.
     *
     * @param isPublic {@code true} to make preview URLs public, {@code false} to make them private
     * @throws DaytonaException if the update fails
     */
    public void setPublic(boolean isPublic) {
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.updatePublicStatus(id, isPublic, null));
        if (response != null) {
            populateFromDTO(response);
        }
    }

    /**
     * Sets Sandbox auto-stop interval.
     *
     * @param minutes idle minutes before automatic stop
     * @throws DaytonaException if the update fails
     */
    public void setAutostopInterval(int minutes) {
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.setAutostopInterval(id, BigDecimal.valueOf(minutes), null));
        if (response != null) {
            populateFromDTO(response);
        }
    }

    /**
     * Sets Sandbox auto-pause interval.
     *
     * @param minutes idle minutes before automatic pause (0 means disabled)
     * @throws DaytonaException if the update fails
     */
    public void setAutoPauseInterval(int minutes) {
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.setAutoPauseInterval(id, BigDecimal.valueOf(minutes), null));
        if (response != null) {
            populateFromDTO(response);
        }
    }

    /**
     * Sets Sandbox auto-archive interval.
     *
     * @param minutes minutes in stopped state before automatic archive
     * @throws DaytonaException if the update fails
     */
    public void setAutoArchiveInterval(int minutes) {
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.setAutoArchiveInterval(id, BigDecimal.valueOf(minutes), null));
        if (response != null) {
            populateFromDTO(response);
        }
    }

    /**
     * Sets Sandbox auto-delete interval.
     *
     * @param minutes minutes before automatic deletion after stop
     * @throws DaytonaException if the update fails
     */
    public void setAutoDeleteInterval(int minutes) {
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.setAutoDeleteInterval(id, BigDecimal.valueOf(minutes), null));
        if (response != null) {
            populateFromDTO(response);
        }
    }

    /**
     * Sets Sandbox TTL (time to live) in minutes. Set to 0 to disable the TTL.
     * The deadline is computed server-side; call {@link #refreshData()} and read the updated
     * value via {@link #getAutoDestroyAt()}.
     *
     * @param ttlMinutes minutes until the Sandbox is destroyed, or 0 to disable
     * @throws IllegalArgumentException if ttlMinutes is negative
     * @throws DaytonaException if the update fails
     */
    public void setTtl(int ttlMinutes) {
        if (ttlMinutes < 0) {
            throw new IllegalArgumentException("ttlMinutes must be a non-negative integer");
        }
        ExceptionMapper.callMain(() -> sandboxApi.setTtl(id, BigDecimal.valueOf(ttlMinutes), null));
    }

    /**
     * Updates outbound network policy on the runner (block all, restore access, or CIDR allow list),
     * and/or replaces or removes the Sandbox's outbound proxy URL.
     *
     * <p>Set {@code outboundProxyUrl} to a new URL to replace the proxy of a Sandbox created with one,
     * for example to rotate its credentials, or to an empty string to remove it (the Sandbox then
     * egresses directly). Removal is permanent for the Sandbox, so to switch proxies send the new URL
     * instead. A proxy cannot be added to a Sandbox created without one. On supported runners a running
     * Sandbox switches without a restart; otherwise, and for a stopped or archived Sandbox, the new URL
     * is used from the next start. It can be combined with the other settings; such a call is not
     * atomic: if it fails, the other settings may or may not have been applied. Retrying the same call
     * is safe.
     * A blank (whitespace-only) value is refused. While the runner applies the new URL, other changes
     * to the Sandbox may be refused with a conflict; retry them.
     *
     * <pre>{@code
     * // Rotate the proxy credentials
     * sandbox.updateNetworkSettings(new UpdateSandboxNetworkSettings()
     *         .outboundProxyUrl("http://user:new-pass@proxy.example.com:3128"));
     * }</pre>
     *
     * @param settings request body; at least one of networkBlockAll, networkAllowList, domainAllowList
     *     or outboundProxyUrl must be set
     * @throws DaytonaException if the update fails
     */
    public void updateNetworkSettings(UpdateSandboxNetworkSettings settings) {
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.updateNetworkSettings(id, settings, null));
        if (response != null) {
            populateFromDTO(response);
        }
    }

    /**
     * Replaces the set of vault secrets mounted in this Sandbox.
     *
     * <p>Each key is an environment variable name and each value is the name of an existing
     * organization Secret. Pass an empty map to detach all secrets.
     *
     * <p>The Sandbox receives placeholders, substituted only in HTTPS request headers to allowed
     * hosts. Configure host restrictions on the organization Secret through {@link SecretService},
     * not this method. Secrets created with omitted or empty {@code hosts} permit any HTTPS
     * destination. Set a narrow list of exact provider hostnames for every Secret.
     * See {@link SecretService} for supported transports and host restrictions. Provision Secrets
     * from a trusted host or the dashboard before mounting their names.
     *
     * <p>Live environment updates are best-effort. If the runner cannot apply an update, restart
     * the Sandbox to apply the persisted changes.
     * New environment variables are only visible to processes spawned after the update; a Sandbox
     * created without secrets must be restarted for newly attached secrets to work.
     *
     * @param secrets non-null map of environment variable name to organization Secret name; every
     *                referenced Secret name must already exist in the organization
     * @throws DaytonaException if the update fails
     */
    public void updateSecrets(Map<String, String> secrets) {
        List<Map<String, String>> wireList = new ArrayList<Map<String, String>>();
        for (Map.Entry<String, String> entry : secrets.entrySet()) {
            wireList.add(Collections.singletonMap(entry.getKey(), entry.getValue()));
        }
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(
                () -> sandboxApi.updateSandboxSecrets(id, new UpdateSandboxSecrets().secrets(wireList), null));
        if (response != null) {
            populateFromDTO(response);
        }
    }

    /**
     * Returns home directory path for Sandbox user.
     *
     * @return absolute home directory path
     * @throws DaytonaException if the request fails
     */
    public String getUserHomeDir() {
        io.daytona.toolbox.client.model.UserHomeDirResponse value = ExceptionMapper.callToolbox(() -> infoApi.getUserHomeDir());
        return value == null ? "" : asString(value.getDir());
    }

    /**
     * Gets the most recent resource usage sample directly from the sandbox daemon.
     *
     * <p>Unlike {@link #getMetrics}, which returns aggregated historical samples, this returns
     * the single current reading without going through the telemetry backend.
     *
     * @return the current resource usage sample for the sandbox
     * @throws DaytonaException if the request fails
     */
    public SandboxMetrics getMetricsLatest() {
        return sandboxMetricsFromSystemMetrics(ExceptionMapper.callToolbox(() -> systemApi.getSystemMetrics()));
    }

    /**
     * Gets historical time-series resource usage metrics for the sandbox.
     *
     * <p>When the deployment runs a dedicated Analytics API, metrics are fetched from it directly;
     * otherwise they are fetched through the control-plane telemetry proxy. A {@code null} start
     * defaults to the sandbox creation time; a {@code null} end defaults to the current time.
     * Samples are returned ordered ascending by timestamp.
     *
     * @param start start of the time range, or {@code null} for the sandbox creation time
     * @param end end of the time range, or {@code null} for the current time
     * @return time-ordered usage samples over the requested range
     * @throws DaytonaNotFoundException if the sandbox was not found, for example because it has
     *         been deleted; retrying does not help
     * @throws DaytonaRateLimitException if the request was rate limited, for example its access
     *         check on a burst of first calls across many sandboxes; retry after the delay in the
     *         {@code retry-after} header ({@link DaytonaException#getHeaders()})
     * @throws DaytonaAuthenticationException if the API key or token was not accepted
     * @throws DaytonaException if the request fails for another reason
     */
    public List<SandboxMetrics> getMetrics(OffsetDateTime start, OffsetDateTime end) {
        OffsetDateTime to = end != null ? end : OffsetDateTime.now();
        OffsetDateTime from = start != null ? start
                : (createdAt != null ? OffsetDateTime.parse(createdAt) : to);

        String analyticsApiUrl = analyticsApiUrlProvider.get();

        if (analyticsApiUrl != null && !analyticsApiUrl.isEmpty()) {
            if (!ApiSuppliedUrl.allowed(analyticsApiUrl, config.getApiUrl())) {
                throw new DaytonaException(ApiSuppliedUrl.REFUSED_ANALYTICS_URL_MESSAGE);
            }
            List<ModelsMetricPoint> points = ExceptionMapper.callAnalytics(
                    () -> buildAnalyticsTelemetryApi(analyticsApiUrl)
                            .organizationOrganizationIdSandboxSandboxIdTelemetryMetricsGet(
                                    organizationId, id, from.toString(), to.toString(),
                                    String.join(",", SANDBOX_METRIC_NAMES)));
            return pivotSandboxMetricPoints(points);
        }

        MetricsResponse response = ExceptionMapper.callMain(
                () -> sandboxApi.getSandboxMetrics(id, from, to, null, SANDBOX_METRIC_NAMES));
        return pivotSandboxMetrics(response.getSeries());
    }

    private io.daytona.analytics.api.client.api.TelemetryApi buildAnalyticsTelemetryApi(String analyticsApiUrl) {
        io.daytona.analytics.api.client.ApiClient client = new io.daytona.analytics.api.client.ApiClient();
        client.setHttpClient(ApiSuppliedUrl.noRedirects(client.getHttpClient()));
        client.setBasePath(trimTrailingSlash(analyticsApiUrl));
        client.setApiKey(apiKey);
        client.setApiKeyPrefix("Bearer");
        return new io.daytona.analytics.api.client.api.TelemetryApi(client);
    }

    private void addMetricPoint(Map<String, Map<String, Double>> buckets, String name, String timestamp, Number value) {
        String field = SANDBOX_METRIC_FIELD_BY_NAME.get(name);
        if (field == null || timestamp == null || value == null) {
            return;
        }
        buckets.computeIfAbsent(timestamp, k -> new HashMap<>()).put(field, value.doubleValue());
    }

    private List<SandboxMetrics> pivotSandboxMetrics(List<MetricSeries> series) {
        Map<String, Map<String, Double>> buckets = new TreeMap<>();
        if (series != null) {
            for (MetricSeries s : series) {
                if (s.getDataPoints() == null) {
                    continue;
                }
                for (MetricDataPoint point : s.getDataPoints()) {
                    addMetricPoint(buckets, s.getMetricName(), point.getTimestamp(), point.getValue());
                }
            }
        }
        return buildSandboxMetricsFromBuckets(buckets);
    }

    private List<SandboxMetrics> pivotSandboxMetricPoints(List<ModelsMetricPoint> points) {
        Map<String, Map<String, Double>> buckets = new TreeMap<>();
        if (points != null) {
            for (ModelsMetricPoint p : points) {
                addMetricPoint(buckets, p.getMetricName(), p.getTimestamp(), p.getValue());
            }
        }
        return buildSandboxMetricsFromBuckets(buckets);
    }

    private List<SandboxMetrics> buildSandboxMetricsFromBuckets(Map<String, Map<String, Double>> buckets) {
        List<SandboxMetrics> result = new ArrayList<>();
        for (Map.Entry<String, Map<String, Double>> entry : buckets.entrySet()) {
            Map<String, Double> v = entry.getValue();
            result.add(new SandboxMetrics(
                    (int) v.getOrDefault("cpuCount", 0.0).doubleValue(),
                    v.getOrDefault("cpuUsedPct", 0.0),
                    (long) v.getOrDefault("diskTotal", 0.0).doubleValue(),
                    (long) v.getOrDefault("diskUsed", 0.0).doubleValue(),
                    (long) v.getOrDefault("memTotal", 0.0).doubleValue(),
                    (long) v.getOrDefault("memUsed", 0.0).doubleValue(),
                    (long) v.getOrDefault("memCache", 0.0).doubleValue(),
                    OffsetDateTime.parse(entry.getKey())));
        }
        return result;
    }

    private SandboxMetrics sandboxMetricsFromSystemMetrics(SystemMetrics m) {
        OffsetDateTime ts = m.getTimestamp() != null ? OffsetDateTime.parse(m.getTimestamp()) : OffsetDateTime.now();
        return new SandboxMetrics(
                m.getCpuCount() != null ? m.getCpuCount() : 0,
                m.getCpuUsedPct() != null ? m.getCpuUsedPct() : 0.0,
                m.getDiskTotal() != null ? m.getDiskTotal() : 0L,
                m.getDiskUsed() != null ? m.getDiskUsed() : 0L,
                m.getMemTotal() != null ? m.getMemTotal() : 0L,
                m.getMemUsed() != null ? m.getMemUsed() : 0L,
                m.getMemCache() != null ? m.getMemCache() : 0L,
                ts);
    }

    /**
     * Returns current working directory path.
     *
     * @return absolute working directory path
     * @throws DaytonaException if the request fails
     */
    public String getWorkDir() {
        io.daytona.toolbox.client.model.WorkDirResponse value = ExceptionMapper.callToolbox(() -> infoApi.getWorkDir());
        return value == null ? "" : asString(value.getDir());
    }

    /**
     * Updates the Sandbox daemon's process environment.
     *
     * <p>Newly spawned processes, sessions, and PTYs inherit the change; already-running
     * processes keep their environment.
     *
     * @param env environment variables to set in the daemon's process environment
     * @throws DaytonaException if the update fails
     */
    public void updateEnv(Map<String, String> env) {
        updateEnv(env, null);
    }

    /**
     * Updates the Sandbox daemon's process environment.
     *
     * <p>Newly spawned processes, sessions, and PTYs inherit the change; already-running
     * processes keep their environment.
     *
     * @param env environment variables to set in the daemon's process environment; {@code null} to set none
     * @param unset environment variable names to remove; {@code null} to remove none
     * @throws DaytonaException if the update fails
     */
    public void updateEnv(Map<String, String> env, List<String> unset) {
        io.daytona.toolbox.client.model.UpdateEnvRequest request = new io.daytona.toolbox.client.model.UpdateEnvRequest();
        if (env != null) request.set(env);
        if (unset != null) request.unset(unset);
        // The daemon responds with a status message, not the resulting environment.
        ExceptionMapper.callToolbox(() -> serverApi.updateEnv(request));
    }

    /**
     * Creates a pre-signed URL for downloading a file from the Sandbox.
     *
     * <p>The URL works with any HTTP client without auth headers and stays valid across
     * sandbox restarts (downloads succeed only while the sandbox is running). The signing
     * key is cached locally for up to 15 seconds; if the key was rotated from another
     * client, URLs may be rejected until the cache refreshes.</p>
     *
     * <pre>{@code
     * String url = sandbox.downloadUrl("/home/user/report.pdf", null);
     * // curl "$url" -o report.pdf
     * }</pre>
     *
     * @param path Path to the file in the Sandbox.
     * @param ttlSeconds How long the URL stays valid, in seconds. Defaults to 3600. Zero or negative means never expires.
     * @return Pre-signed download URL.
     * @throws DaytonaException if the signing key cannot be fetched.
     */
    public String downloadUrl(String path, Long ttlSeconds) {
        String proxyUrl = allowedToolboxProxyUrl();
        return FileUrlSigning.buildSignedFileUrl(
                proxyUrl,
                getId(),
                "/files/download",
                "GET",
                path,
                ensureSigningKey(),
                ttlSeconds
        );
    }

    /**
     * Creates a pre-signed URL for downloading a file from the Sandbox.
     *
     * @param path Path to the file in the Sandbox.
     * @return Pre-signed download URL.
     * @throws DaytonaException if the signing key cannot be fetched.
     */
    public String downloadUrl(String path) {
        return downloadUrl(path, null);
    }

    /**
     * Creates a pre-signed URL for uploading a file to the Sandbox.
     *
     * <p>Send a POST request with the file as multipart/form-data. The URL works with any
     * HTTP client without auth headers. The signing key is cached locally for up to
     * 15 seconds; if the key was rotated from another client, URLs may be rejected
     * until the cache refreshes.</p>
     *
     * <pre>{@code
     * String url = sandbox.uploadUrl("/home/user/data.bin", null);
     * // curl -X POST -F "file=@local.bin" "$url"
     * }</pre>
     *
     * @param path Destination path for the uploaded file in the Sandbox.
     * @param ttlSeconds How long the URL stays valid, in seconds. Defaults to 3600. Zero or negative means never expires.
     * @return Pre-signed upload URL.
     * @throws DaytonaException if the signing key cannot be fetched.
     */
    public String uploadUrl(String path, Long ttlSeconds) {
        String proxyUrl = allowedToolboxProxyUrl();
        return FileUrlSigning.buildSignedFileUrl(
                proxyUrl,
                getId(),
                "/files/upload-v2",
                "POST",
                path,
                ensureSigningKey(),
                ttlSeconds
        );
    }

    /**
     * Creates a pre-signed URL for uploading a file to the Sandbox.
     *
     * @param path Destination path for the uploaded file in the Sandbox.
     * @return Pre-signed upload URL.
     * @throws DaytonaException if the signing key cannot be fetched.
     */
    public String uploadUrl(String path) {
        return uploadUrl(path, null);
    }

    /**
     * Rotates the sandbox signing key, invalidating all previously signed URLs.
     *
     * @throws DaytonaException if the signing key rotation fails.
     */
    public void rotateSigningKey() {
        String signingKey = ExceptionMapper.callMain(() -> sandboxApi.rotateSigningKey(id, null));
        this.signingKey = signingKey;
        this.signingKeyFetchedAt = System.currentTimeMillis() / 1000;
    }

    /**
     * Waits until Sandbox reaches {@code started} state.
     *
     * @param timeoutSeconds maximum seconds to wait; {@code 0} disables timeout
     * @throws DaytonaException if timeout is invalid, state becomes failure, or timeout expires
     */
    public void waitUntilStarted(long timeoutSeconds) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        if ("started".equalsIgnoreCase(state)) {
            return;
        }
        waitForState(STARTED_STATES, ERROR_STATES, timeoutSeconds, false);
    }

    /**
     * Waits for a resize operation to complete.
     *
     * @param timeoutSeconds maximum seconds to wait; {@code 0} disables timeout
     * @throws DaytonaException if resize times out or fails
     */
    public void waitForResizeComplete(long timeoutSeconds) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        if (!"resizing".equalsIgnoreCase(state)) {
            return;
        }
        waitForState(RESIZE_TARGET_STATES, ERROR_STATES, timeoutSeconds, false);
    }

    /**
     * Refreshes local Sandbox fields from latest API state. After refresh, all fields
     * — including those not returned by {@link Daytona#list} — are populated.
     *
     * @throws DaytonaException if refresh fails
     */
    public void refreshData() {
        fetchData();
    }

    /** Refreshes like {@link #refreshData()}; returns whether the API returned the sandbox. */
    private boolean fetchData() {
        io.daytona.api.client.model.Sandbox data = ExceptionMapper.callMain(() -> sandboxApi.getSandbox(id, null, null));
        if (data == null) {
            return false;
        }
        populateFromDTO(data);
        return true;
    }

    /**
     * Applies a lifecycle operation's response; older servers may return an empty body, then the
     * sandbox is read instead. Returns whether the cached state now comes from the response or that read.
     */
    private boolean applyOperationResponse(io.daytona.api.client.model.Sandbox response) {
        if (response != null && response.getState() != null) {
            populateFromDTO(response);
            return true;
        }
        return fetchData();
    }

    /**
     * Copies fields from the full {@link io.daytona.api.client.model.Sandbox} DTO onto this instance.
     *
     * <p>Populates every field, including those not returned by the list endpoint (env,
     * networkBlockAll, kvm, networkAllowList, volumes, buildInfo, backupCreatedAt).
     */
    private void populateFromDTO(io.daytona.api.client.model.Sandbox d) {
        if (d == null) {
            return;
        }
        populateCommonFields(
                d.getId(), d.getName(), d.getOrganizationId(), d.getSnapshot(), d.getUser(),
                d.getLabels(), d.getPublic(), d.getTarget(),
                d.getCpu(), d.getGpu(), d.getSpot(), d.getSpotEvictedAt(), d.getQueueTimedOutAt(), d.getMemory(), d.getDisk(),
                d.getErrorReason(), d.getRecoverable(),
                d.getBackupState() == null ? null : d.getBackupState().getValue(),
                d.getAutoStopInterval(), d.getAutoPauseInterval(), d.getAutoArchiveInterval(), d.getAutoDeleteInterval(),
                d.getCreatedAt(), d.getUpdatedAt(), d.getLastActivityAt(), d.getAutoDestroyAt(), d.getQueueTimeout(),
                d.getToolboxProxyUrl(),
                d.getSandboxClass() == null ? null : SandboxClass.fromValue(d.getSandboxClass().getValue()),
                d.getWarmPoolId(), d.getGpuType(), d.getDesiredState(), d.getDaemonVersion()
        );

        // Fields only present on the full Sandbox DTO.
        this.env = d.getEnv() == null ? new HashMap<String, String>() : new HashMap<String, String>(d.getEnv());
        this.networkBlockAll = d.getNetworkBlockAll();
        this.kvm = d.getKvm();
        this.networkAllowList = d.getNetworkAllowList();
        this.domainAllowList = d.getDomainAllowList();
        this.outboundProxyUrl = d.getOutboundProxyUrl();
        this.otelEndpointOverride = d.getOtelEndpointOverride();
        this.volumes = d.getVolumes() == null ? null : Collections.unmodifiableList(d.getVolumes());
        this.buildInfo = d.getBuildInfo();
        this.backupCreatedAt = d.getBackupCreatedAt();
        if (d.getNodeCount() != null) this.nodeCount = d.getNodeCount();
        if (d.getTopologyGeneration() != null) this.topologyGeneration = d.getTopologyGeneration();
        if (d.getDegraded() != null) this.degraded = d.getDegraded();
        if (toolboxApiClient != null) nodes.update(d);

        applyState(d.getState() == null ? "" : d.getState().getValue());
    }

    /**
     * Copies fields from a {@link SandboxListItem} DTO onto this instance.
     *
     * <p>The list endpoint omits env, networkBlockAll, kvm, networkAllowList, volumes, buildInfo, and
     * backupCreatedAt; those fields remain {@code null} until {@link #refreshData()} is called.
     */
    private void populateFromDTO(SandboxListItem d) {
        if (d == null) {
            return;
        }
        populateCommonFields(
                d.getId(), d.getName(), d.getOrganizationId(), d.getSnapshot(), d.getUser(),
                d.getLabels(), d.getPublic(), d.getTarget(),
                d.getCpu(), d.getGpu(), d.getSpot(), d.getSpotEvictedAt(), d.getQueueTimedOutAt(), d.getMemory(), d.getDisk(),
                d.getErrorReason(), d.getRecoverable(),
                d.getBackupState() == null ? null : d.getBackupState().getValue(),
                d.getAutoStopInterval(), d.getAutoPauseInterval(), d.getAutoArchiveInterval(), d.getAutoDeleteInterval(),
                d.getCreatedAt(), d.getUpdatedAt(), d.getLastActivityAt(), d.getAutoDestroyAt(), d.getQueueTimeout(),
                d.getToolboxProxyUrl(),
                d.getSandboxClass(), d.getWarmPoolId(), d.getGpuType(), d.getDesiredState(), d.getDaemonVersion()
        );

        applyState(d.getState() == null ? "" : d.getState().getValue());
    }

    // Shared population logic for fields present on both Sandbox and SandboxListItem DTOs.
    // Takes already-extracted values (rather than the DTO itself) so the two type-safe overloads
    // above can each call it without referencing the other DTO's enum types.
    private void populateCommonFields(
            String id, String name, String organizationId, String snapshot, String user,
            Map<String, String> labels, Boolean isPublic, String target,
            Integer cpu, Integer gpu, Boolean spot, String spotEvictedAt, String queueTimedOutAt,
            Integer memory, Integer disk,
            String errorReason, Boolean recoverable, String backupState,
            BigDecimal autoStopInterval, BigDecimal autoPauseInterval, BigDecimal autoArchiveInterval, BigDecimal autoDeleteInterval,
            String createdAt, String updatedAt, String lastActivityAt, String autoDestroyAt, Integer queueTimeout,
            String toolboxProxyUrl,
            SandboxClass sandboxClass, String warmPoolId, GpuType gpuType,
            SandboxDesiredState desiredState, String daemonVersion) {
        this.id = asString(id);
        this.name = asString(name);
        this.organizationId = asString(organizationId);
        this.snapshot = snapshot;
        this.user = asString(user);
        this.labels = labels == null ? new HashMap<String, String>() : new HashMap<String, String>(labels);
        this.isPublic = isPublic;
        this.target = asString(target);
        this.cpu = cpu == null ? 0 : cpu.intValue();
        this.gpu = gpu == null ? 0 : gpu.intValue();
        this.spot = spot != null && spot;
        this.spotEvictedAt = spotEvictedAt;
        this.queueTimedOutAt = queueTimedOutAt;
        this.memory = memory == null ? 0 : memory.intValue();
        this.disk = disk == null ? 0 : disk.intValue();
        this.errorReason = errorReason;
        this.recoverable = recoverable;
        this.backupState = backupState;
        this.autoStopInterval = autoStopInterval == null ? null : autoStopInterval.intValue();
        this.autoPauseInterval = autoPauseInterval == null ? null : autoPauseInterval.intValue();
        this.autoArchiveInterval = autoArchiveInterval == null ? null : autoArchiveInterval.intValue();
        this.autoDeleteInterval = autoDeleteInterval == null ? null : autoDeleteInterval.intValue();
        this.createdAt = createdAt;
        this.updatedAt = updatedAt;
        this.lastActivityAt = lastActivityAt;
        String newProxyUrl = asString(toolboxProxyUrl);
        if (!newProxyUrl.isBlank() && !newProxyUrl.equals(this.toolboxProxyUrl)) {
            this.toolboxProxyUrl = newProxyUrl;
            if (this.toolboxApiClient != null) {
                this.toolboxApiClient.setBasePath(trimTrailingSlash(newProxyUrl) + "/" + this.id);
                nodes.updateProxy(newProxyUrl);
            }
        }
        this.autoDestroyAt = autoDestroyAt;
        this.queueTimeout = queueTimeout;
        this.sandboxClass = sandboxClass;
        this.warmPoolId = warmPoolId;
        this.gpuType = gpuType;
        this.desiredState = desiredState;
        this.daemonVersion = daemonVersion;
    }

    private void applyState(String newState) {
        if (newState == null || newState.equals(this.state)) {
            return;
        }
        this.state = newState;
        for (StateWaiter waiter : stateWaiters) {
            waiter.onStateChanged(newState, queueTimedOutAt != null, spotEvictedAt != null, errorReason);
        }
    }

    // Reads only the state, so slim payloads ({sandbox: {id, state, ...}, oldState, newState}) work.
    private void handleEvent(String eventName, JsonNode data) {
        if (EventDispatcher.SUBSCRIPTION_REJECTED_EVENT.equals(eventName)) {
            for (Poller poller : activePollers) {
                poller.wake();
            }
            return;
        }
        if (data == null || !data.isObject()) {
            return;
        }

        boolean hasReason = false;
        JsonNode eventSandbox = data.get("sandbox");
        if (eventSandbox != null && eventSandbox.isObject()) {
            // Set before the state: a wait that ends on an error state reports this reason. The event omits the
            // field when the sandbox has none.
            JsonNode reason = eventSandbox.path("errorReason");
            hasReason = reason.isTextual();
            this.errorReason = hasReason ? reason.asText() : null;
        }

        JsonNode stateNode = data.path("newState");
        if (!stateNode.isTextual()) {
            JsonNode sandboxNode = data.has("sandbox") ? data.get("sandbox") : data;
            if (sandboxNode != null) {
                stateNode = sandboxNode.path("state");
            }
        }
        if (!stateNode.isTextual()) {
            return;
        }
        String newState = stateNode.asText();
        stateEventCount.incrementAndGet();

        if (!hasReason && stateWaiters.stream().anyMatch(waiter -> waiter.errorStates.contains(newState))) {
            // An error state without its reason: read the sandbox first, so the wait's error carries it.
            // Off the event thread, which must not block on HTTP.
            REFRESH_EXECUTOR.submit(() -> {
                try {
                    if (!fetchData()) {
                        // An empty body carries nothing to read; the event's state still ends the wait.
                        applyState(newState);
                        return;
                    }
                    for (StateWaiter waiter : stateWaiters) {
                        notifyWaiterOfCurrentState(waiter);
                    }
                } catch (Exception e) {
                    applyState(newState);
                }
            });
            return;
        }
        applyState(newState);
    }

    /**
     * Takes the state subscription for an operation's wait: before the operation's request when the
     * sandbox id is known, so every state change after the request arrives as an event.
     */
    private PreparedStateWait prepareStateWait() {
        // Baseline first: the handler runs on the dispatcher thread, so an event can arrive as soon as
        // the subscribe is in place. Any event or reconnect from then on changes it, and the wait reads first.
        long stateEventCountBefore = stateEventCount.get();
        long connectionEpochBefore = subscriptionManager.connectionEpoch();
        String subId = subscriptionManager.subscribe(id, this::handleEvent,
                Collections.singletonList(SANDBOX_STATE_UPDATED_EVENT));
        boolean live = subId != null && subscriptionManager.isEventBacked(id);
        return new PreparedStateWait(subId, live, stateEventCountBefore, connectionEpochBefore);
    }

    /**
     * A subscription taken before an operation's request. The operation's wait takes it over;
     * {@link #release()} drops it if the wait never did (request failed, or no wait was needed).
     */
    private final class PreparedStateWait {
        private String subId;
        private final boolean live;
        private final long stateEventCountAtSubscribe;
        private final long connectionEpochAtSubscribe;
        // Whether the cached state comes from the operation's response or a successful read taken after
        // subscribing; without it the wait must read first.
        private boolean freshState;

        PreparedStateWait(String subId, boolean live, long stateEventCountAtSubscribe, long connectionEpochAtSubscribe) {
            this.subId = subId;
            this.live = live;
            this.stateEventCountAtSubscribe = stateEventCountAtSubscribe;
            this.connectionEpochAtSubscribe = connectionEpochAtSubscribe;
        }

        void setFreshState(boolean freshState) {
            this.freshState = freshState;
        }

        String takeSubscription() {
            String taken = subId;
            subId = null;
            return taken;
        }

        // Every later change arrives as an event when the subscription was live before the request, the
        // connection did not drop since (events sent while it was down are lost) and no state event raced
        // the response, so the wait's first read is redundant. An error or unexpected destroyed state from
        // the response, or a state not read after subscribing, still gets the read, and so does a
        // subscription that expired during the request (a new one would have missed the changes in between).
        boolean canSkipFirstRead(Set<String> targetStates, Set<String> errorStates) {
            String responseState = state;
            boolean responseStateIsFailure = responseState != null
                    && (errorStates.contains(responseState)
                    || (DESTROYED_STATES.contains(responseState) && !targetStates.contains(responseState)));
            return live && freshState && subId != null && subscriptionManager.refresh(subId)
                    && subscriptionManager.isEventBacked(id)
                    && subscriptionManager.connectionEpoch() == connectionEpochAtSubscribe
                    && stateEventCount.get() == stateEventCountAtSubscribe
                    && !responseStateIsFailure;
        }

        void release() {
            String toRelease = takeSubscription();
            if (toRelease != null) {
                subscriptionManager.unsubscribe(toRelease);
            }
        }
    }

    /**
     * Waits for one of {@code targetStates}. The wait holds its own subscription to this
     * Sandbox's state events for its whole duration and releases it on every exit, and polls
     * the state as a safety net at the interval chosen by {@link WaitPollCadence}, which is
     * re-evaluated before every poll.
     */
    private void waitForState(Set<String> targetStates, Set<String> errorStates,
                              long timeoutSeconds, boolean safeRefresh) {
        waitForState(targetStates, errorStates, timeoutSeconds, safeRefresh, null);
    }

    /**
     * @param prepared subscription taken before the operation's request, or {@code null}; the wait
     *                 takes it over once it starts polling, the caller releases it otherwise
     */
    private void waitForState(Set<String> targetStates, Set<String> errorStates,
                              long timeoutSeconds, boolean safeRefresh, PreparedStateWait prepared) {
        StateWaiter waiter = new StateWaiter(targetStates, errorStates);
        stateWaiters.add(waiter);

        try {
            String current = state;
            if (current != null && targetStates.contains(current)) {
                return;
            }
            // Fast-fail only on a cached destroyed state with a lifecycle marker
            // (queue timeout / spot eviction). A cached ERROR must still survive
            // one refresh, so it is deliberately not evaluated here.
            if (current != null && DESTROYED_STATES.contains(current) && !targetStates.contains(current)
                    && (queueTimedOutAt != null || spotEvictedAt != null)) {
                notifyWaiterOfCurrentState(waiter);
                waiter.throwIfError(this);
            }

            Poller poller = new Poller(waiter, safeRefresh);
            try {
                if (prepared != null) {
                    boolean skipFirstRead = prepared.canSkipFirstRead(targetStates, errorStates);
                    poller.start(prepared.takeSubscription(), skipFirstRead);
                } else {
                    poller.start();
                }
                boolean completed;
                if (timeoutSeconds > 0) {
                    completed = waiter.latch.await(timeoutSeconds, TimeUnit.SECONDS);
                } else {
                    waiter.latch.await();
                    completed = true;
                }

                if (!completed) {
                    poller.stop();
                    try {
                        if (safeRefresh) {
                            refreshDataSafe();
                        } else {
                            refreshData();
                        }
                    } catch (Exception ignored) {
                    }
                    // applyState no-ops when the state is unchanged, so
                    // explicitly evaluate for a persistent error state.
                    notifyWaiterOfCurrentState(waiter);
                    if (waiter.isResolved()) {
                        waiter.throwIfError(this);
                        return;
                    }
                    throw new DaytonaTimeoutException("Sandbox " + id + " did not reach target state within " + timeoutSeconds + " seconds");
                }
                waiter.throwIfError(this);
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                throw new DaytonaException("Interrupted while waiting for sandbox state change", e);
            } finally {
                poller.stop();
            }
        } finally {
            stateWaiters.remove(waiter);
        }
    }

    /** Test seam: sees each poll delay a wait's cadence decides, and returns the delay to schedule. */
    @FunctionalInterface
    interface PollScheduleHook {
        long schedule(long decidedMillis, boolean subscribed, boolean eventBacked);
    }

    /**
     * The poll cadence of one wait; it keeps the fallback backoff between polls. Without a
     * subscription the fast interval applies unchanged; with one, every interval is jittered by
     * {@code random}, a uniform source in [0, 1]. A stretch of being event-backed restarts the
     * fallback backoff at its first interval. Not thread-safe: the poller calls it under its lock.
     */
    static final class WaitPollCadence {
        private final DoubleSupplier random;
        private double fallbackIntervalMillis = FALLBACK_POLL_INTERVAL_MILLIS;

        WaitPollCadence(DoubleSupplier random) {
            this.random = random;
        }

        long millis(boolean subscribed, boolean eventBacked) {
            if (!subscribed) {
                return POLL_ONLY_INTERVAL_MILLIS;
            }
            if (eventBacked) {
                fallbackIntervalMillis = FALLBACK_POLL_INTERVAL_MILLIS;
                return jitter(EVENT_BACKED_POLL_INTERVAL_MILLIS);
            }
            double interval = fallbackIntervalMillis;
            advance();
            return jitter(interval);
        }

        /**
         * Delay after a retryable poll error, in any mode: the longest of the mode's interval, the fallback
         * backoff and Retry-After, then one backoff step, so repeated errors slow every wait down. When
         * Retry-After decides, it gets upward jitter only, so waits told the same never retry together nor early.
         */
        long retryMillis(boolean subscribed, boolean eventBacked, long retryAfterMillis) {
            double factor = 1 + POLL_JITTER * (2 * random.getAsDouble() - 1);
            double mode = !subscribed ? POLL_ONLY_INTERVAL_MILLIS : eventBacked ? EVENT_BACKED_POLL_INTERVAL_MILLIS * factor : 0;
            double delay = Math.max(mode, fallbackIntervalMillis * factor);
            if (retryAfterMillis > delay) {
                delay = retryAfterMillis * (1 + POLL_JITTER * random.getAsDouble());
            }
            advance();
            return Math.round(delay);
        }

        private void advance() {
            fallbackIntervalMillis = Math.min(fallbackIntervalMillis * FALLBACK_POLL_GROWTH, FALLBACK_POLL_MAX_INTERVAL_MILLIS);
        }

        private long jitter(double intervalMillis) {
            return Math.round(intervalMillis * (1 + POLL_JITTER * (2 * random.getAsDouble() - 1)));
        }
    }

    /**
     * The {@code Retry-After} of a retryable poll error in milliseconds (seconds or an HTTP date), at most
     * {@link #MAX_RETRY_AFTER_MILLIS}; 0 when absent, negative, non-finite or unparseable.
     */
    static long retryAfterMillis(DaytonaException error, long nowMillis) {
        String value = null;
        for (Map.Entry<String, String> header : error.getHeaders().entrySet()) {
            if ("retry-after".equalsIgnoreCase(header.getKey())) {
                value = header.getValue();
            }
        }
        if (value == null || value.trim().isEmpty()) {
            return 0;
        }
        value = value.trim();
        // Whole seconds only (RFC 9110 delay-seconds), as in the other SDKs.
        if (value.matches("\\d+")) {
            double seconds = Double.parseDouble(value);
            return Double.isFinite(seconds) ? (long) Math.min(seconds * 1000, MAX_RETRY_AFTER_MILLIS) : 0;
        }
        try {
            long date = java.time.ZonedDateTime.parse(value, java.time.format.DateTimeFormatter.RFC_1123_DATE_TIME)
                    .toInstant().toEpochMilli();
            return Math.min(Math.max(0, date - nowMillis), MAX_RETRY_AFTER_MILLIS);
        } catch (java.time.format.DateTimeParseException notADate) {
            return 0;
        }
    }

    static boolean isRetryablePollError(DaytonaException error) {
        int status = error.getStatusCode();
        return status == 429 || status == 502 || status == 503 || status == 504;
    }

    /**
     * Polls the Sandbox state for one wait and owns the wait's event subscription, which is
     * created by {@link #start()} and released by {@link #stop()}. One read runs at a time, and the next
     * poll is scheduled once it has finished, so there is a single tick chain per wait.
     */
    private final class Poller {
        private final StateWaiter waiter;
        private final boolean safeRefresh;
        private final Object pollLock = new Object();
        private final WaitPollCadence cadence = new WaitPollCadence(pollJitter != null
                ? pollJitter
                : () -> ThreadLocalRandom.current().nextDouble());
        private final PollScheduleHook scheduleHook = pollScheduleHook;
        // All guarded by pollLock.
        private boolean stopped;
        private String subId;
        private ScheduledFuture<?> next;
        private boolean reading;

        Poller(StateWaiter waiter, boolean safeRefresh) {
            this.waiter = waiter;
            this.safeRefresh = safeRefresh;
        }

        void start() {
            synchronized (pollLock) {
                subId = subscribe();
            }
            activePollers.add(this);
            schedule(0);
        }

        void start(String preparedSubId, boolean skipFirstRead) {
            synchronized (pollLock) {
                subId = preparedSubId;
            }
            activePollers.add(this);
            if (skipFirstRead && preparedSubId != null) {
                scheduleNext(null);
            } else {
                schedule(0);
            }
        }

        /**
         * The subscription was rejected, so no events come: read now. A read already running covers the state,
         * and the next poll is chosen when it returns.
         */
        void wake() {
            synchronized (pollLock) {
                if (stopped || reading) {
                    return;
                }
            }
            schedule(0);
        }

        void stop() {
            activePollers.remove(this);
            String toRelease;
            synchronized (pollLock) {
                stopped = true;
                if (next != null) {
                    next.cancel(false);
                    next = null;
                }
                toRelease = subId;
                subId = null;
            }
            if (toRelease != null) {
                subscriptionManager.unsubscribe(toRelease);
            }
        }

        private String subscribe() {
            return subscriptionManager.subscribe(id, Sandbox.this::handleEvent,
                    Collections.singletonList(SANDBOX_STATE_UPDATED_EVENT));
        }

        /** Schedules the next tick, replacing any pending one. */
        private void schedule(long delayMillis) {
            synchronized (pollLock) {
                if (stopped) {
                    return;
                }
                if (next != null) {
                    next.cancel(false);
                }
                next = POLL_SCHEDULER.schedule(this::tick, delayMillis, TimeUnit.MILLISECONDS);
            }
        }

        private void tick() {
            synchronized (pollLock) {
                if (stopped || waiter.isResolved()) {
                    return;
                }
                if (reading) {
                    // A tick that raced a running read: the read covers it, and schedules the next poll.
                    return;
                }
                reading = true;
            }
            REFRESH_EXECUTOR.submit(() -> {
                Long retryAfter = null;
                try {
                    retryAfter = runPollingRefresh(waiter, safeRefresh);
                } finally {
                    afterRead(retryAfter);
                }
            });
        }

        private void afterRead(Long retryAfter) {
            synchronized (pollLock) {
                reading = false;
                if (stopped || waiter.isResolved()) {
                    return;
                }
                // Chosen now, after the read: a rejection that came during it already switched the mode.
                scheduleNext(retryAfter);
            }
        }

        /**
         * Keeps the wait's subscription alive (subscribing again if it expired) and schedules the next poll
         * at the normal cadence, or with backoff when {@code retryAfter} is set.
         */
        private void scheduleNext(Long retryAfter) {
            synchronized (pollLock) {
                if (stopped) {
                    return;
                }
                if (subId == null || !subscriptionManager.refresh(subId)) {
                    subId = subscribe();
                }
                boolean subscribed = subId != null;
                boolean eventBacked = subscribed && subscriptionManager.isEventBacked(id);
                long delay = retryAfter == null
                        ? cadence.millis(subscribed, eventBacked)
                        : cadence.retryMillis(subscribed, eventBacked, retryAfter);
                schedule(scheduleHook == null ? delay : scheduleHook.schedule(delay, subscribed, eventBacked));
            }
        }
    }

    /** Like {@link #fetchData()}, but a 404 means the sandbox is destroyed. */
    private boolean refreshDataSafe() {
        try {
            return fetchData();
        } catch (DaytonaNotFoundException e) {
            applyState("destroyed");
            return true;
        }
    }

    /** One poll of a wait; returns Retry-After (0 when absent) for a retryable error, else null. */
    private Long runPollingRefresh(StateWaiter waiter, boolean safeRefresh) {
        try {
            if (safeRefresh) {
                refreshDataSafe();
            } else {
                refreshData();
            }
            // applyState no-ops when the state is unchanged, so explicitly
            // notify the waiter after each successful refresh.
            notifyWaiterOfCurrentState(waiter);
        } catch (Exception e) {
            if (e instanceof DaytonaException && isRetryablePollError((DaytonaException) e)) {
                return retryAfterMillis((DaytonaException) e, System.currentTimeMillis());
            }
            waiter.onPollError(e instanceof RuntimeException ? (RuntimeException) e : new DaytonaException(e.getMessage(), e));
        }
        return null;
    }

    private void notifyWaiterOfCurrentState(StateWaiter waiter) {
        String current = this.state;
        if (current != null) {
            waiter.onStateChanged(current, queueTimedOutAt != null, spotEvictedAt != null, errorReason);
        }
    }

    private static class StateWaiter {
        final Set<String> targetStates;
        final Set<String> errorStates;
        final AtomicReference<String> resolvedState = new AtomicReference<>();
        final AtomicReference<RuntimeException> pollError = new AtomicReference<>();
        final CountDownLatch latch = new CountDownLatch(1);
        // The error reason that came with resolvedState; a refresh still in flight may replace the sandbox's after.
        volatile String resolvedReason;

        StateWaiter(Set<String> targetStates, Set<String> errorStates) {
            this.targetStates = targetStates;
            this.errorStates = errorStates;
        }

        void onStateChanged(String newState, boolean queueTimedOut, boolean spotEvicted, String errorReason) {
            boolean terminalDestroyed = DESTROYED_STATES.contains(newState)
                    && !targetStates.contains(newState)
                    && (queueTimedOut || spotEvicted);
            if (targetStates.contains(newState) || errorStates.contains(newState) || terminalDestroyed) {
                if (resolvedState.compareAndSet(null, newState)) {
                    resolvedReason = errorReason;
                    latch.countDown();
                }
            }
        }

        boolean isResolved() {
            return resolvedState.get() != null || pollError.get() != null;
        }

        void onPollError(RuntimeException error) {
            if (pollError.compareAndSet(null, error)) {
                latch.countDown();
            }
        }

        void throwIfError(Sandbox sandbox) {
            RuntimeException refreshFailure = pollError.get();
            if (refreshFailure != null) {
                throw refreshFailure;
            }

            String resolved = resolvedState.get();
            if (DESTROYED_STATES.contains(resolved) && !targetStates.contains(resolved)) {
                if (sandbox.queueTimedOutAt != null) {
                    String waited = sandbox.queueTimeout == null
                            ? ""
                            : " " + sandbox.queueTimeout + (sandbox.queueTimeout == 1 ? " minute" : " minutes");
                    throw new DaytonaQueueTimeoutException(
                            "Sandbox " + sandbox.id + " was destroyed after waiting" + waited
                                    + " for a runner (queue timed out at " + sandbox.queueTimedOutAt + ")"
                    );
                }
                if (sandbox.spotEvictedAt != null) {
                    throw new DaytonaSpotEvictedException(
                            "Sandbox " + sandbox.id + " was evicted by spot preemption at "
                                    + sandbox.spotEvictedAt
                    );
                }
            }
            if (resolved != null && errorStates.contains(resolved)) {
                throw new DaytonaException("Sandbox " + sandbox.id + " entered error state: " + resolved
                        + ", error reason: " + resolvedReason);
            }
        }
    }

    private String asString(Object value) {
        return value == null ? "" : String.valueOf(value);
    }

    private String ensureSigningKey() {
        String key = this.signingKey;
        if (key == null || (System.currentTimeMillis() / 1000 - this.signingKeyFetchedAt) > 15) {
            key = ExceptionMapper.callMain(() -> sandboxApi.getSandboxSigningKey(id, null));
            this.signingKey = key;
            this.signingKeyFetchedAt = System.currentTimeMillis() / 1000;
        }
        return key;
    }

    private static String trimTrailingSlash(String value) {
        if (value == null) {
            return "";
        }
        String output = value;
        while (output.endsWith("/")) {
            output = output.substring(0, output.length() - 1);
        }
        return output;
    }

    /**
     * Forks this Sandbox, creating a new Sandbox with an identical filesystem.
     * Uses default timeout of 60 seconds.
     *
     * <p>Example usage:
     * <pre>{@code
     * Sandbox forked = sandbox.fork();
     * System.out.println(forked.getId());
     * }</pre>
     *
     * @return the forked {@link Sandbox} in started state
     * @throws DaytonaException if the fork operation fails or times out
     */
    public Sandbox fork() {
        return fork(null, 60);
    }

    /**
     * Forks this Sandbox, creating a new Sandbox with an identical filesystem.
     * The forked Sandbox is a copy-on-write clone of the original.
     *
     * <p>Example usage:
     * <pre>{@code
     * Sandbox forked = sandbox.fork("my-fork", 120);
     * System.out.println(forked.getId());
     * }</pre>
     *
     * @param name optional name for the forked Sandbox; {@code null} for auto-generated
     * @param timeoutSeconds maximum seconds to wait for the forked Sandbox to start; {@code 0} disables timeout
     * @return the forked {@link Sandbox} in started state
     * @throws DaytonaException if the fork operation fails or times out
     */
    public Sandbox fork(String name, long timeoutSeconds) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        ForkSandbox forkReq = new ForkSandbox();
        if (name != null) {
            forkReq.setName(name);
        }
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(
            () -> sandboxApi.forkSandbox(id, forkReq, null)
        );
        Sandbox forked = new Sandbox(sandboxApi, config, response, analyticsApiUrlProvider, subscriptionManager);
        if (STARTED_STATES.contains(forked.state)) {
            return forked;
        }
        // The fork's id is only known from the response, so subscribe right after it. The fork endpoint
        // returns before the new sandbox starts, so the transition still arrives as an event.
        PreparedStateWait prepared = forked.prepareStateWait();
        // Constructing the fork fetches a missing proxy URL (older servers), which widens the gap
        // before the subscription; read first then.
        boolean proxyUrlInResponse = response != null
                && response.getToolboxProxyUrl() != null && !response.getToolboxProxyUrl().isEmpty();
        prepared.setFreshState(response != null && response.getState() != null && proxyUrlInResponse);
        try {
            forked.waitForState(STARTED_STATES, ERROR_STATES, timeoutSeconds, false, prepared);
        } finally {
            prepared.release();
        }
        return forked;
    }

    /**
     * Forks this Sandbox, creating a new Sandbox with an identical filesystem.
     * Uses default timeout of 60 seconds.
     *
     * @return the forked {@link Sandbox} in started state
     * @throws DaytonaException if the fork operation fails or times out
     * @deprecated Use {@link #fork()} instead. This method will be removed in a future version.
     */
    @Deprecated
    public Sandbox experimentalFork() {
        return fork(null, 60);
    }

    /**
     * Forks this Sandbox, creating a new Sandbox with an identical filesystem.
     * The forked Sandbox is a copy-on-write clone of the original.
     *
     * @param name optional name for the forked Sandbox; {@code null} for auto-generated
     * @param timeoutSeconds maximum seconds to wait for the forked Sandbox to start; {@code 0} disables timeout
     * @return the forked {@link Sandbox} in started state
     * @throws DaytonaException if the fork operation fails or times out
     * @deprecated Use {@link #fork(String, long)} instead. This method will be removed in a future version.
     */
    @Deprecated
    public Sandbox experimentalFork(String name, long timeoutSeconds) {
        return fork(name, timeoutSeconds);
    }

    /**
     * Creates a filesystem-only snapshot of this Sandbox with a 60-second timeout.
     * A VM Sandbox generally has to be stopped first.
     *
     * <p>Example usage:
     * <pre>{@code
     * sandbox.createSnapshot("my-snapshot");
     * }</pre>
     *
     * @param name name for the new snapshot
     * @throws DaytonaException if the snapshot operation fails
     */
    public void createSnapshot(String name) {
        createSnapshot(name, 60, false);
    }

    /**
     * Creates a filesystem-only snapshot of this Sandbox. A VM Sandbox generally has to be
     * stopped first. To include memory, use {@link #createSnapshot(String, long, boolean)}.
     *
     * <p>Example usage:
     * <pre>{@code
     * sandbox.createSnapshot("my-snapshot", 120);
     * }</pre>
     *
     * @param name name for the new snapshot
     * @param timeoutSeconds maximum seconds to wait for the snapshot operation to complete; {@code 0} disables timeout
     * @throws DaytonaException if the snapshot operation fails
     */
    public void createSnapshot(String name, long timeoutSeconds) {
        createSnapshot(name, timeoutSeconds, false);
    }

    /**
     * Creates a snapshot from the current state of this Sandbox.
     *
     * <p>The snapshot captures the Sandbox's filesystem and can be used to create new Sandboxes.
     * With {@code includeMemory} enabled, it also captures the Sandbox's memory. The Sandbox
     * temporarily enters the {@code snapshotting} state and returns to its previous state when complete.
     *
     * <p>Memory snapshots require a running Windows or Linux VM Sandbox without a GPU.
     * Container Sandboxes do not support memory snapshots. For a filesystem-only snapshot,
     * a VM Sandbox generally has to be stopped first.
     *
     * <p>Example usage:
     * <pre>{@code
     * sandbox.createSnapshot("my-snapshot", 120);
     * sandbox.createSnapshot("my-memory-snapshot", 300, true); // running VM Sandbox, with memory
     * }</pre>
     *
     * @param name name for the new snapshot
     * @param timeoutSeconds maximum seconds to wait for the snapshot operation to complete; {@code 0} disables timeout
     * @param includeMemory whether to also capture the Sandbox's memory; defaults to {@code false}
     * @throws DaytonaException if the snapshot operation fails
     */
    public void createSnapshot(String name, long timeoutSeconds, boolean includeMemory) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        CreateSandboxSnapshot req = new CreateSandboxSnapshot();
        req.setName(name);
        req.setIncludeMemory(includeMemory);
        io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(
            () -> sandboxApi.createSandboxSnapshot(id, req, null)
        );
        if (response != null) {
            populateFromDTO(response);
        }
        waitForSnapshotComplete(timeoutSeconds);
    }

    /**
     * Creates a snapshot from the current state of this Sandbox.
     * Uses default timeout of 60 seconds.
     *
     * @param name name for the new snapshot
     * @throws DaytonaException if the snapshot operation fails
     * @deprecated Use {@link #createSnapshot(String)} instead. This method will be removed in a future version.
     */
    @Deprecated
    public void experimentalCreateSnapshot(String name) {
        createSnapshot(name, 60);
    }

    /**
     * Creates a snapshot from the current state of this Sandbox.
     * The Sandbox will temporarily enter a 'snapshotting' state and return to its previous state when complete.
     *
     * @param name name for the new snapshot
     * @param timeoutSeconds maximum seconds to wait for the snapshot operation to complete; {@code 0} disables timeout
     * @throws DaytonaException if the snapshot operation fails
     * @deprecated Use {@link #createSnapshot(String, long)} instead. This method will be removed in a future version.
     */
    @Deprecated
    public void experimentalCreateSnapshot(String name, long timeoutSeconds) {
        createSnapshot(name, timeoutSeconds);
    }

    private void waitForSnapshotComplete(long timeoutSeconds) {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be non-negative");
        }
        if (!"snapshotting".equalsIgnoreCase(state)) {
            return;
        }
        waitForState(SNAPSHOT_TARGET_STATES, ERROR_STATES, timeoutSeconds, false);
    }

    /**
     * Pauses the Sandbox, freezing all running processes.
     * Uses default timeout of 60 seconds.
     *
     * @throws DaytonaException if the pause operation fails
     */
    public void pause() throws DaytonaException {
        pause(60);
    }

    /**
     * Pauses the Sandbox, freezing all running processes.
     * Completes when the Sandbox has left the {@code pausing} state — any non-error
     * terminal state (paused, stopped, archived, etc.) is accepted.
     *
     * @param timeoutSeconds maximum time to wait in seconds (0 = no timeout)
     * @throws DaytonaException if timeout is negative or the operation fails/times out
     */
    public void pause(long timeoutSeconds) throws DaytonaException {
        if (timeoutSeconds < 0) {
            throw new DaytonaException("Timeout must be a non-negative number");
        }
        long startTime = System.currentTimeMillis();
        PreparedStateWait prepared = prepareStateWait();
        try {
            io.daytona.api.client.model.Sandbox response = ExceptionMapper.callMain(() -> sandboxApi.pauseSandbox(id, null));
            prepared.setFreshState(applyOperationResponse(response));
            if (PAUSE_TARGET_STATES.contains(state)) {
                return;
            }
            long elapsed = (System.currentTimeMillis() - startTime) / 1000;
            long remaining = timeoutSeconds > 0 ? Math.max(1, timeoutSeconds - elapsed) : 0;
            waitForState(PAUSE_TARGET_STATES, ERROR_STATES, remaining, false, prepared);
        } finally {
            prepared.release();
        }
    }

    /** @return Sandbox ID. */
    public String getId() { return id; }
    /** @return Sandbox name. */
    public String getName() { return name; }
    /** @return organization ID that owns this Sandbox. */
    public String getOrganizationId() { return organizationId; }
    /** @return Daytona snapshot used to create this Sandbox, or {@code null} if none. */
    public String getSnapshot() { return snapshot; }
    /** @return OS user running in the Sandbox. */
    public String getUser() { return user; }
    /** @return custom labels attached to the Sandbox. */
    public Map<String, String> getLabels() { return labels; }
    /** @return whether the Sandbox HTTP preview is publicly accessible. */
    public Boolean getPublic() { return isPublic; }
    /** @return target region/environment where the Sandbox runs. */
    public String getTarget() { return target; }
    /** @return allocated CPU cores. */
    public int getCpu() { return cpu; }
    /** @return allocated GPU units. */
    public int getGpu() { return gpu; }

    /**
     * Returns whether this is a spot GPU Sandbox.
     *
     * <p>Spot Sandboxes may be instantly terminated to free capacity for on-demand GPU Sandboxes.
     *
     * @return {@code true} when the Sandbox is preemptible.
     */
    public boolean isSpot() { return spot; }

    /** @return when the Sandbox was evicted by spot preemption, or {@code null} when it was not. */
    public String getSpotEvictedAt() { return spotEvictedAt; }
    /** @return when the Sandbox queue timed out before runner assignment, or {@code null}. */
    public String getQueueTimedOutAt() { return queueTimedOutAt; }
    /** @return allocated memory in GiB. */
    public int getMemory() { return memory; }
    /** @return allocated disk in GiB. */
    public int getDisk() { return disk; }
    /** @return current lifecycle state (e.g. "started", "stopped"). */
    public String getState() { return state; }
    /** @return error message if the Sandbox is in an error state, or {@code null}. */
    public String getErrorReason() { return errorReason; }
    /** @return whether the Sandbox error is recoverable, or {@code null} if unknown. */
    public Boolean getRecoverable() { return recoverable; }
    /** @return current state of the Sandbox backup as a string, or {@code null}. */
    public String getBackupState() { return backupState; }
    /** @return auto-stop interval in minutes (0 means disabled). */
    public Integer getAutoStopInterval() { return autoStopInterval; }
    /** @return auto-pause interval in minutes (0 means disabled). */
    public Integer getAutoPauseInterval() { return autoPauseInterval; }
    /** @return auto-archive interval in minutes. */
    public Integer getAutoArchiveInterval() { return autoArchiveInterval; }
    /** @return auto-delete interval in minutes (negative means disabled). */
    public Integer getAutoDeleteInterval() { return autoDeleteInterval; }
    /** @return when the Sandbox was created, or {@code null}. */
    public String getCreatedAt() { return createdAt; }
    /** @return when the Sandbox was last updated, or {@code null}. */
    public String getUpdatedAt() { return updatedAt; }
    /** @return when the Sandbox last had activity, or {@code null}. */
    public String getLastActivityAt() { return lastActivityAt; }
    /** @return when the Sandbox expires, or {@code null} if no TTL is set. */
    public String getAutoDestroyAt() { return autoDestroyAt; }
    /** @return minutes to wait for runner assignment before queue timeout, or {@code null}. */
    public Integer getQueueTimeout() { return queueTimeout; }
    /** @return toolbox proxy URL. */
    public String getToolboxProxyUrl() { return toolboxProxyUrl; }
    /** @return sandbox class (e.g. linux-vm, container), or {@code null} when not set. */
    public SandboxClass getSandboxClass() { return sandboxClass; }
    /** @return warm-pool ID the Sandbox belongs to, or {@code null} when not in a warm pool. */
    public String getWarmPoolId() { return warmPoolId; }
    /** @return GPU type (e.g. H100), or {@code null} when the Sandbox has no GPU. */
    public GpuType getGpuType() { return gpuType; }
    /** @return desired lifecycle state requested by the user, or {@code null} when not set. */
    public SandboxDesiredState getDesiredState() { return desiredState; }
    /** @return version of the Daytona daemon running in the Sandbox, or {@code null} when unknown. */
    public String getDaemonVersion() { return daemonVersion; }

    /**
     * Returns Sandbox environment variables.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return environment map, or {@code null} if not yet populated
     */
    public Map<String, String> getEnv() { return env; }
    /**
     * Returns whether all network access is blocked for this Sandbox.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return block-all flag, or {@code null} if not yet populated
     */
    public Boolean getNetworkBlockAll() { return networkBlockAll; }
    /**
     * Whether the sandbox exposes KVM (/dev/kvm) to its guest.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return KVM flag, or {@code null} if not yet populated
     */
    public Boolean getKvm() { return kvm; }
    /**
     * Returns the comma-separated CIDR allow list, if any.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return allow list, or {@code null}
     */
    public String getNetworkAllowList() { return networkAllowList; }
    /**
     * Returns the comma-separated list of allowed domains, if any.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return allowed domains, or {@code null}
     */
    public String getDomainAllowList() { return domainAllowList; }
    /**
     * Returns the outbound proxy URL to route the sandbox HTTP(S) traffic through, if any.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     * Applied via the HTTP(S)_PROXY environment variables; combine with domainAllowList for
     * network-layer enforcement.
     *
     * @return outbound proxy URL, or {@code null}
     */
    public String getOutboundProxyUrl() { return outboundProxyUrl; }
    /**
     * Returns volumes attached to the Sandbox.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return immutable list of attached volumes, or {@code null} if not yet populated
     */
    public List<SandboxVolume> getVolumes() { return volumes; }
    /**
     * Returns build information if the Sandbox was created from a dynamic build.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return build info, or {@code null}
     */
    public BuildInfo getBuildInfo() { return buildInfo; }
    /**
     * Returns the creation timestamp of the last backup.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return backup timestamp, or {@code null}
     */
    public String getBackupCreatedAt() { return backupCreatedAt; }
    /**
     * Returns the OpenTelemetry collector endpoint override for this Sandbox.
     *
     * <p>Not returned by {@link Daytona#list}; call {@link #refreshData()} on each item to populate.
     *
     * @return OTel endpoint URL, or {@code null}
     */
    public String getOtelEndpointOverride() { return otelEndpointOverride; }

    /** @return process operations facade. */
    public Process getProcess() { return process; }
    /** @return file-system operations facade. */
    public FileSystem getFs() { return fs; }
    /** @return Git operations facade. */
    public Git getGit() { return git; }
    io.daytona.toolbox.client.ApiClient getToolboxApiClient() { return toolboxApiClient; }

    /**
     * The toolbox URL, read once and checked; throws before anything is sent when it may not be
     * used. The error names no URL.
     */
    private String allowedToolboxProxyUrl() {
        String proxyUrl = toolboxProxyUrl;
        if (!ApiSuppliedUrl.allowed(proxyUrl, config.getApiUrl())) {
            throw new DaytonaException(ApiSuppliedUrl.REFUSED_TOOLBOX_URL_MESSAGE);
        }
        return proxyUrl;
    }
    String getApiKey() { return apiKey; }

    String getApiUrl() { return config.getApiUrl(); }
}
