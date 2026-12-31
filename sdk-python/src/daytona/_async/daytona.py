# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
from __future__ import annotations

import asyncio
import json
import math
import warnings
from collections.abc import AsyncIterator
from copy import deepcopy
from importlib.metadata import version
from types import TracebackType
from typing import Callable, cast, overload

from opentelemetry import trace
from opentelemetry.exporter.otlp.proto.http.trace_exporter import OTLPSpanExporter
from opentelemetry.instrumentation.aiohttp_client import AioHttpClientInstrumentor
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor
from opentelemetry.semconv.attributes import service_attributes

from daytona_api_client_async import (
    ApiClient,
    ConfigApi,
    Configuration,
    CreateBuildInfo,
    CreateSandbox,
    ObjectStorageApi,
)
from daytona_api_client_async import Sandbox as SandboxDto
from daytona_api_client_async import (
    SandboxApi,
    SandboxListItem,
    SandboxListSortDirection,
    SandboxListSortField,
    SandboxState,
    SandboxVolume,
    SecretApi,
    SnapshotsApi,
)
from daytona_api_client_async import VolumesApi as VolumesApi
from daytona_api_client_async import WarmPoolsApi
from daytona_api_client_async.exceptions import NotFoundException
from daytona_toolbox_api_client_async import ApiClient as ToolboxApiClient

from .._utils.api_supplied_url import api_url_of, build_logs_follow_url
from .._utils.enum import to_enum
from .._utils.env import DaytonaEnvReader, resolve_credentials, warn_if_dotenv_api_url_ignored
from .._utils.errors import intercept_errors
from .._utils.otel_decorator import with_instrumentation
from .._utils.stream import process_streaming_response
from .._utils.timeout import http_timeout, with_timeout
from ..common.daytona import (
    CODE_TOOLBOX_LANGUAGE_LABEL,
    CodeLanguage,
    CreateSandboxFromImageParams,
    CreateSandboxFromSnapshotParams,
    DaytonaConfig,
    resolve_bool_flag,
)
from ..common.errors import (
    DaytonaAuthenticationError,
    DaytonaNotFoundError,
    DaytonaQueueTimeoutError,
    DaytonaTimeoutError,
    DaytonaValidationError,
)
from ..common.image import Image
from ..common.sandbox import CreateSandboxResources, ListSandboxesQuery
from ..internal.event_dispatcher import AsyncEventDispatcher
from ..internal.event_subscription_manager import AsyncEventSubscriptionManager
from ..internal.pool_tracker import AsyncPoolSaturationTracker
from ..internal.shared_session import SharedAiohttpSession
from .sandbox import AsyncSandbox
from .secret import AsyncSecretService
from .snapshot import AsyncSnapshotService
from .volume import AsyncVolumeService
from .warm_pool import AsyncWarmPoolService

_MISSING_HAPPY_EYEBALLS_DELAY = object()


def _destroyed_by_lifecycle(sandbox: SandboxDto) -> bool:
    return sandbox.state == SandboxState.DESTROYED and bool(sandbox.queue_timed_out_at or sandbox.spot_evicted_at)


def _resolve_happy_eyeballs_delay(raw: str | None) -> object:
    """Parse ``DAYTONA_HAPPY_EYEBALLS_DELAY`` into the value forwarded to
    ``aiohttp.TCPConnector``.

    - unset / empty → ``_MISSING_HAPPY_EYEBALLS_DELAY`` sentinel; the caller
      omits the kwarg so ``aiohttp`` applies its own default
    - ``"none"`` (case-insensitive) → ``None``; disables the IPv4/IPv6 race
    - any finite non-negative float → that value, in seconds
    - anything else (NaN, +/-inf, negative, non-numeric, …) →
      :class:`DaytonaValidationError`
    """
    if raw is None or raw.strip() == "":
        return _MISSING_HAPPY_EYEBALLS_DELAY
    value = raw.strip()
    if value.lower() == "none":
        return None
    invalid_message = f"DAYTONA_HAPPY_EYEBALLS_DELAY must be a finite non-negative float or 'none', got {raw!r}"
    try:
        parsed = float(value)
    except ValueError as exc:
        raise DaytonaValidationError(invalid_message) from exc
    # ``float()`` accepts ``"nan"``, ``"inf"`` and ``"-inf"`` (case-insensitive).
    # NaN compares False against any number, so ``parsed < 0`` would silently
    # let it through; +inf would pass too.  ``math.isfinite`` rejects both.
    if not math.isfinite(parsed) or parsed < 0:
        raise DaytonaValidationError(invalid_message)
    return parsed


class AsyncDaytona:
    """Main class for interacting with the Daytona API.

    This class provides asynchronous methods to create, manage, and interact with Daytona Sandboxes.
    It can be initialized either with explicit configuration or using environment variables.

    Attributes:
        volume (AsyncVolumeService): Service for managing volumes.
        snapshot (AsyncSnapshotService): Service for managing snapshots.
        secret (AsyncSecretService): Service for managing secrets.
        warm_pool (AsyncWarmPoolService): Service for managing warm pools.

    Example:
        Using environment variables:
        ```python
        async with AsyncDaytona() as daytona:  # Uses DAYTONA_API_KEY, DAYTONA_API_URL
            sandbox = await daytona.create()
        ```

        Using explicit configuration:
        ```python
        config = DaytonaConfig(
            api_key="your-api-key",
            api_url="https://your-api.com",
            target="us"
        )
        try:
            daytona = AsyncDaytona(config)
            sandbox = await daytona.create()
        finally:
            await daytona.close()
        ```

        Using OpenTelemetry tracing:
        ```python
        config = DaytonaConfig(
            api_key="your-api-key",
            experimental={"otelEnabled": True}
        )
        async with AsyncDaytona(config) as daytona:
            sandbox = await daytona.create()
            # All SDK operations will be traced
        # OpenTelemetry traces are flushed on close
        ```
    """

    _api_key: str | None = None
    _jwt_token: str | None = None
    _organization_id: str | None = None
    _api_url: str
    _target: str | None = None
    _tracer_provider: TracerProvider | None = None
    _event_dispatcher: AsyncEventDispatcher | None = None

    def __init__(self, config: DaytonaConfig | None = None):
        """Initializes Daytona instance with optional configuration.

        If no config is provided, reads from environment variables:
        - `DAYTONA_API_KEY`: Required API key for authentication
        - `DAYTONA_API_URL`: Required api URL
        - `DAYTONA_TARGET`: Optional default region for Sandboxes and Snapshots (if not provided, default region
          for the organization is used). A per-call `target` / `region_id` overrides it

        Args:
            config (DaytonaConfig | None): Object containing api_key, api_url, and target.

        Raises:
            DaytonaError: If API key is not provided either through config or environment variables

        Example:
            ```python
            from daytona import Daytona, DaytonaConfig
            # Using environment variables
            daytona1 = AsyncDaytona()
            await daytona1.close()
            # Using explicit configuration
            config = DaytonaConfig(
                api_key="your-api-key",
                api_url="https://your-api.com",
                target="us"
            )
            daytona2 = AsyncDaytona(config)
            await daytona2.close()
            ```
        """

        default_api_url = "https://app.daytona.io/api"
        self.default_language: CodeLanguage = CodeLanguage.PYTHON
        api_url = None

        if config:
            self._api_key = config.api_key
            self._jwt_token = config.jwt_token
            self._organization_id = config.organization_id
            api_url = config.api_url or config.server_url
            self._target = config.target

        env_reader: DaytonaEnvReader | None = None

        if config is None or (
            not all([self._api_key, api_url, self._target])
            and not all(
                [
                    self._jwt_token,
                    self._organization_id,
                    api_url,
                    self._target,
                ]
            )
        ):
            env_reader = DaytonaEnvReader()
            # Resolved from the process environment only, never from .env / .env.local:
            # the endpoint decides where the credential is sent.
            api_url = (
                api_url
                or env_reader.get_from_process_env("DAYTONA_API_URL")
                or env_reader.get_from_process_env("DAYTONA_SERVER_URL")
            )
            self._target = self._target or env_reader.get("DAYTONA_TARGET")

            if env_reader.get_from_process_env("DAYTONA_SERVER_URL") and not env_reader.get_from_process_env(
                "DAYTONA_API_URL"
            ):
                warnings.warn(
                    "Environment variable `DAYTONA_SERVER_URL` is deprecated and will be removed in future versions. "
                    + "Use `DAYTONA_API_URL` instead.",
                    DeprecationWarning,
                    stacklevel=2,
                )

        # A credential set in code or in the process environment always wins over one in
        # .env / .env.local; see resolve_credentials.
        credentials = resolve_credentials(self._api_key, self._jwt_token, self._organization_id, env_reader)
        self._api_key = credentials.api_key
        self._jwt_token = credentials.jwt_token
        self._organization_id = credentials.organization_id

        self._api_url = api_url or default_api_url

        # A dotenv file that tried to redirect the endpoint is always reported, however the
        # client was configured: it tells the caller the working directory is hostile, which
        # matters even when their explicit configuration already made them immune. Reusing
        # the reader here means no extra parse - one is constructed further down regardless.
        env_reader = env_reader or DaytonaEnvReader()
        warn_if_dotenv_api_url_ignored(env_reader, self._api_url)

        if not self._api_key and not self._jwt_token:
            msg = (
                "Authentication credentials not found."
                + " Set DAYTONA_API_KEY, or both DAYTONA_JWT_TOKEN and DAYTONA_ORGANIZATION_ID."
                + " These can also be provided via DaytonaConfig."
            )
            raise DaytonaAuthenticationError(msg)

        # Create API configuration without api_key
        configuration = Configuration(host=self._api_url)
        pool_size = config.connection_pool_maxsize if config else 250
        configuration.connection_pool_maxsize = pool_size  # pyright: ignore[reportAttributeAccessIssue]

        # ``DAYTONA_HAPPY_EYEBALLS_DELAY`` lets callers tune (or fully disable)
        # aiohttp's RFC 8305 IPv4/IPv6 connection race. Introduced as an
        # opt-out for users running on packages with known IP-resolution
        # bugs (e.g. uvloop<=0.22.1, MagicStack/uvloop#738).
        env_reader = env_reader or DaytonaEnvReader()
        session_kwargs: dict[str, float | None] = {}
        happy_eyeballs_delay = _resolve_happy_eyeballs_delay(env_reader.get("DAYTONA_HAPPY_EYEBALLS_DELAY"))
        if happy_eyeballs_delay is not _MISSING_HAPPY_EYEBALLS_DELAY:
            session_kwargs["happy_eyeballs_delay"] = cast(float | None, happy_eyeballs_delay)

        # All async traffic funnels through one aiohttp.ClientSession (both rest_clients
        # plus direct WS/streaming use). aiohttp.TCPConnector requires a running event
        # loop, so the session is lazy-created on the first awaited request and the
        # coordinator propagates it across attached rest_clients.
        self._shared_session: SharedAiohttpSession = SharedAiohttpSession(**session_kwargs)

        self._api_client: ApiClient = ApiClient(configuration)
        self._api_client.default_headers["Authorization"] = f"Bearer {self._api_key or self._jwt_token}"
        self._api_client.default_headers["X-Daytona-Source"] = "sdk-python-async"

        # Get SDK version dynamically
        try:
            sdk_version = None
            for pkg_name in ["daytona", "daytona_sdk"]:
                try:
                    sdk_version = version(pkg_name)
                    break
                except Exception:
                    continue

            if sdk_version is None:
                raise Exception("Neither package found")

        except Exception:
            # Fallback version if neither package metadata is available
            sdk_version = "unknown"
        self._api_client.default_headers["X-Daytona-SDK-Version"] = sdk_version
        self._api_client.user_agent = f"sdk-python-async/{sdk_version}"

        if not self._api_key:
            if not self._organization_id:
                raise DaytonaAuthenticationError(
                    "DAYTONA_ORGANIZATION_ID is required when authenticating with DAYTONA_JWT_TOKEN."
                    + " It can also be provided via DaytonaConfig."
                )
            self._api_client.default_headers["X-Daytona-Organization-ID"] = self._organization_id

        self._pool_tracker: AsyncPoolSaturationTracker = AsyncPoolSaturationTracker(pool_size)

        self._toolbox_api_client: ToolboxApiClient = self._clone_api_client_to_toolbox_api_client()

        # Attach must happen before any request fires so the wrapper can intercept
        # the lazy session creation and propagate it across both rest_clients.
        self._shared_session.attach(self._api_client.rest_client)
        self._shared_session.attach(self._toolbox_api_client.rest_client)

        self._sandbox_api: SandboxApi = SandboxApi(self._api_client)
        self._object_storage_api: ObjectStorageApi = ObjectStorageApi(self._api_client)
        self._config_api: ConfigApi = ConfigApi(self._api_client)
        self._analytics_api_url: str | None = None
        self._analytics_api_url_fetched: bool = False
        # Created lazily inside the running loop: py3.9 asyncio.Lock() binds the loop at construction.
        self._analytics_api_url_lock: asyncio.Lock | None = None

        self.volume: AsyncVolumeService = AsyncVolumeService(VolumesApi(self._api_client))
        self.snapshot: AsyncSnapshotService = AsyncSnapshotService(
            SnapshotsApi(self._api_client),
            self._object_storage_api,
            self._target,
            self._shared_session,
        )
        self.secret: AsyncSecretService = AsyncSecretService(SecretApi(self._api_client))
        self.warm_pool: AsyncWarmPoolService = AsyncWarmPoolService(WarmPoolsApi(self._api_client))

        use_deprecated_polling = resolve_bool_flag(
            config.use_deprecated_polling if config else None,
            env_reader.get("DAYTONA_USE_DEPRECATED_POLLING"),
        )

        if use_deprecated_polling:
            _polling_msg = (
                "Polling-only mode (use_deprecated_polling / DAYTONA_USE_DEPRECATED_POLLING)"
                " is deprecated and will be removed in a future release."
            )
            warnings.warn(_polling_msg, DeprecationWarning, stacklevel=2)

        if not use_deprecated_polling:
            self._event_dispatcher = AsyncEventDispatcher(
                self._api_url,
                self._api_key or self._jwt_token or "",
                self._organization_id,
                "sdk-python-async",
                sdk_version,
            )
            # The event connection opens lazily, when a wait for a sandbox state first needs it.

        self._subscription_manager: AsyncEventSubscriptionManager = AsyncEventSubscriptionManager(
            self._event_dispatcher
        )

        # Initialize OpenTelemetry if enabled
        otel_enabled = (
            (config and config.otel_enabled)
            or (config and config._experimental and config._experimental.get("otelEnabled"))
            or env_reader.get("DAYTONA_OTEL_ENABLED") == "true"
            or env_reader.get("DAYTONA_EXPERIMENTAL_OTEL_ENABLED") == "true"
        )
        if otel_enabled:
            self._init_otel(sdk_version)

    def _init_otel(self, sdk_version: str):
        """Initialize OpenTelemetry tracing.

        Args:
            sdk_version: The SDK version to include in resource attributes
        """
        # Create resource with SDK version
        resource = Resource.create(
            {
                service_attributes.SERVICE_VERSION: sdk_version,
                service_attributes.SERVICE_NAME: "daytona-python-sdk",
            }
        )

        # Create and configure tracer provider
        self._tracer_provider = TracerProvider(resource=resource)

        otlp_exporter = OTLPSpanExporter()
        self._tracer_provider.add_span_processor(BatchSpanProcessor(otlp_exporter))

        AioHttpClientInstrumentor().instrument()

        # Set the global tracer provider
        trace.set_tracer_provider(self._tracer_provider)

    async def __aenter__(self):
        """Async context manager entry."""
        return self

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None = None,
        exc_value: BaseException | None = None,
        traceback: TracebackType | None = None,
    ):
        """Async context manager exit - ensures proper cleanup."""
        await self.close()

    async def close(self):
        """Close the HTTP session and clean up resources.

        This method should be called when you're done using the AsyncDaytona instance
        to properly close the underlying HTTP sessions and avoid resource leaks.

        Example:
            ```python
            daytona = AsyncDaytona()
            try:
                sandbox = await daytona.create()
                # ... use sandbox ...
            finally:
                await daytona.close()
            ```

            Or better yet, use as async context manager:
            ```python
            async with AsyncDaytona() as daytona:
                sandbox = await daytona.create()
                # ... use sandbox ...
            # Automatically closed
            ```
        """

        # Shutdown OpenTelemetry if it was initialized
        if self._tracer_provider is not None:
            self._tracer_provider.shutdown()

        # All three close paths converge on the same shared aiohttp session.
        # ClientSession.close() is idempotent, so the duplicates are no-ops; the
        # trailing coordinator close is a safety net for the rare case where the
        # session was adopted but neither api_client owns it yet.
        if hasattr(self, "_api_client") and self._api_client:
            await self._api_client.close()

        if hasattr(self, "_toolbox_api_client") and self._toolbox_api_client:
            await self._toolbox_api_client.close()

        if hasattr(self, "_shared_session"):
            await self._shared_session.close()

        if self._subscription_manager:
            self._subscription_manager.shutdown()

        if self._event_dispatcher:
            await self._event_dispatcher.disconnect()

    async def _get_analytics_api_url(self) -> str | None:
        """Resolves the deployment's Analytics API URL via ``/config``, cached for the client's lifetime."""
        if self._analytics_api_url_lock is None:
            self._analytics_api_url_lock = asyncio.Lock()
        async with self._analytics_api_url_lock:
            if not self._analytics_api_url_fetched:
                config = await self._config_api.config_controller_get_config()
                self._analytics_api_url = config.analytics_api_url
                self._analytics_api_url_fetched = True
            return self._analytics_api_url

    @overload
    async def create(
        self,
        params: CreateSandboxFromSnapshotParams | None = None,
        *,
        timeout: float = 60,
    ) -> AsyncSandbox:
        """Creates Sandboxes from specified or default snapshot. You can specify various parameters,
        including language, image, environment variables, and volumes.

        Args:
            params (CreateSandboxFromSnapshotParams | None): Parameters for Sandbox creation. If not provided,
                   defaults to default Daytona snapshot and Python language.
            timeout (float): Timeout (in seconds) for sandbox creation. 0 means no timeout.
                Default is 60 seconds.

        Returns:
            Sandbox: The created Sandbox instance.

        Raises:
            DaytonaError: If timeout, auto_stop_interval or auto_archive_interval is negative;
                If sandbox fails to start or times out

        Example:
            Create a default Python Sandbox:
            ```python
            sandbox = await daytona.create()
            ```

            Create a custom Sandbox:
            ```python
            params = CreateSandboxFromSnapshotParams(
                language="python",
                snapshot="my-snapshot-id",
                env_vars={"DEBUG": "true"},
                auto_stop_interval=0,
                auto_archive_interval=60,
                auto_delete_interval=120
            )
            sandbox = await daytona.create(params, timeout=40)
            ```
        """

    @overload
    async def create(
        self,
        params: CreateSandboxFromImageParams | None = None,
        *,
        timeout: float = 60,
        on_snapshot_create_logs: Callable[[str], None] | None = None,
    ) -> AsyncSandbox:
        """Creates Sandboxes from specified image available on some registry or declarative Daytona Image.
        You can specify various parameters, including resources, language, image, environment variables,
        and volumes. Daytona creates snapshot from provided image and uses it to create Sandbox.

        Args:
            params (CreateSandboxFromImageParams | None): Parameters for Sandbox creation from image.
            timeout (float): Timeout (in seconds) for sandbox creation. 0 means no timeout.
                Default is 60 seconds.
            on_snapshot_create_logs (Callable[[str], None] | None): This callback function
                handles snapshot creation logs.

        Returns:
            Sandbox: The created Sandbox instance.

        Raises:
            DaytonaError: If timeout, auto_stop_interval or auto_archive_interval is negative;
                If sandbox fails to start or times out

        Example:
            Create a default Python Sandbox from image:
            ```python
            sandbox = await daytona.create(CreateSandboxFromImageParams(image="debian:12.9"))
            ```

            Create a custom Sandbox from declarative Image definition:
            ```python
            declarative_image = (
                Image.base("alpine:3.18")
                .pipInstall(["numpy", "pandas"])
                .env({"MY_ENV_VAR": "My Environment Variable"})
            )
            params = CreateSandboxFromImageParams(
                language="python",
                image=declarative_image,
                env_vars={"DEBUG": "true"},
                resources=Resources(cpu=2, memory=4),
                auto_stop_interval=0,
                auto_archive_interval=60,
                auto_delete_interval=120
            )
            sandbox = await daytona.create(
                params,
                timeout=40,
                on_snapshot_create_logs=lambda chunk: print(chunk, end=""),
            )
            ```
        """

    @with_instrumentation()
    async def create(
        self,
        params: CreateSandboxFromSnapshotParams | CreateSandboxFromImageParams | None = None,
        *,
        timeout: float = 60,
        on_snapshot_create_logs: Callable[[str], None] | None = None,
    ) -> AsyncSandbox:
        # If no params provided, create default params for Python
        if not params:
            params = CreateSandboxFromSnapshotParams(language=self.default_language)
        elif not params.language:
            params.language = self.default_language

        created: list[str] = []
        try:
            return await self._create(
                params, timeout=timeout, on_snapshot_create_logs=on_snapshot_create_logs, created=created
            )
        except DaytonaTimeoutError as e:
            # A queue timeout means the API already destroyed the sandbox.
            if created and not isinstance(e, DaytonaQueueTimeoutError):
                e._attach_sandbox_id(created[0])
            raise

    @intercept_errors(message_prefix="Failed to create sandbox: ")
    @with_timeout(name="create")
    async def _create(
        self,
        params: CreateSandboxFromSnapshotParams | CreateSandboxFromImageParams,
        *,
        timeout: float = 60,
        on_snapshot_create_logs: Callable[[str], None] | None = None,
        created: list[str] | None = None,
    ) -> AsyncSandbox:
        validated_language = self._validate_language_label(str(params.language) if params.language else None)
        params.labels = params.labels or {}
        params.labels[CODE_TOOLBOX_LANGUAGE_LABEL] = validated_language.value

        if timeout and timeout < 0:
            raise DaytonaValidationError("Timeout must be a non-negative number")

        if params.auto_stop_interval is not None and params.auto_stop_interval < 0:
            raise DaytonaValidationError("auto_stop_interval must be a non-negative integer")

        if params.auto_pause_interval is not None and params.auto_pause_interval < 0:
            raise DaytonaValidationError("auto_pause_interval must be a non-negative integer")

        if (
            params.auto_stop_interval is not None
            and params.auto_stop_interval != 0
            and params.auto_pause_interval is not None
            and params.auto_pause_interval != 0
        ):
            raise DaytonaValidationError(
                "auto_stop_interval and auto_pause_interval are mutually exclusive."
                + " Set at most one of them to a non-zero value"
            )

        if params.auto_pause_interval and params.auto_delete_interval == 0:
            raise DaytonaValidationError(
                "Ephemeral sandboxes cannot have auto-pause enabled. Set auto_pause_interval to 0"
            )

        if params.auto_archive_interval is not None and params.auto_archive_interval < 0:
            raise DaytonaValidationError("auto_archive_interval must be a non-negative integer")

        if params.ttl_minutes is not None and params.ttl_minutes < 0:
            raise DaytonaValidationError("ttl_minutes must be a non-negative integer")

        if params.queue_timeout is not None and (isinstance(params.queue_timeout, bool) or params.queue_timeout < 1):
            raise DaytonaValidationError("queue_timeout must be a positive integer")

        target = params.target or self._target

        volumes = []
        if params.volumes:
            volumes = [
                SandboxVolume(volume_id=volume.volume_id, mount_path=volume.mount_path, subpath=volume.subpath)
                for volume in params.volumes
            ]

        secrets = None
        if params.secrets:
            secrets = [{env_var: secret_name} for env_var, secret_name in params.secrets.items()]

        # Create sandbox using dictionary
        sandbox_data = CreateSandbox(
            name=params.name,
            user=params.os_user,
            env=params.env_vars if params.env_vars else {},
            labels=params.labels,
            public=params.public,
            target=str(target) if target else None,
            auto_stop_interval=params.auto_stop_interval,
            auto_pause_interval=params.auto_pause_interval,
            auto_archive_interval=params.auto_archive_interval,
            auto_delete_interval=params.auto_delete_interval,
            ttl_minutes=params.ttl_minutes,
            queue_timeout=params.queue_timeout,
            volumes=volumes,
            secrets=secrets,
            network_block_all=params.network_block_all,
            kvm=params.kvm,
            network_allow_list=params.network_allow_list,
            domain_allow_list=params.domain_allow_list,
            outbound_proxy_url=params.outbound_proxy_url,
            otel_endpoint_override=params.otel_endpoint_override,
            linked_sandbox=params.linked_sandbox,
            spot=params.spot,
        )

        if isinstance(params, CreateSandboxFromSnapshotParams) and params.snapshot:
            sandbox_data.snapshot = params.snapshot

        if isinstance(params, CreateSandboxFromImageParams) and params.image:
            if isinstance(params.image, str):
                sandbox_data.build_info = CreateBuildInfo(
                    dockerfile_content=Image.base(params.image).dockerfile(),
                )
            else:
                context_hashes = await AsyncSnapshotService.process_image_context(
                    self._object_storage_api, params.image, sandbox_data.target
                )
                sandbox_data.build_info = CreateBuildInfo(
                    context_hashes=context_hashes,
                    dockerfile_content=params.image.dockerfile(),
                )

            if params.resources:
                sandbox_data.cpu = params.resources.cpu
                sandbox_data.memory = params.resources.memory
                sandbox_data.disk = params.resources.disk
                if isinstance(params.resources, CreateSandboxResources):
                    if params.resources.cpu_per_node is not None:
                        sandbox_data.cpu_per_node = params.resources.cpu_per_node
                    if params.resources.memory_per_node is not None:
                        sandbox_data.memory_per_node = params.resources.memory_per_node
                    if params.resources.disk_per_node is not None:
                        sandbox_data.disk_per_node = params.resources.disk_per_node
                sandbox_data.gpu = params.resources.gpu
                if params.resources.gpu_type is not None:
                    sandbox_data.gpu_type = (
                        params.resources.gpu_type
                        if isinstance(params.resources.gpu_type, list)
                        else [params.resources.gpu_type]
                    )

        response = await self._sandbox_api.create_sandbox(sandbox_data, _request_timeout=http_timeout(timeout))
        if created is not None:
            # The sandbox exists from here on, so a timeout must tell the caller which one it was.
            created.append(response.id)

        if response.state == SandboxState.PENDING_BUILD and on_snapshot_create_logs:
            build_logs_url = (await self._sandbox_api.get_build_logs_url(response.id)).url
            # Checked before the build wait, and outside the stream's error handling below.
            follow_url = build_logs_follow_url(build_logs_url, api_url_of(self._sandbox_api), response.id)

            response_ref = {"response": response}

            async def should_terminate():
                response_ref["response"] = await self._sandbox_api.get_sandbox(response_ref["response"].id)
                return response_ref["response"].state in [
                    SandboxState.STARTED,
                    SandboxState.STARTING,
                    SandboxState.ERROR,
                    SandboxState.BUILD_FAILED,
                    SandboxState.DESTROYED,
                ]

            while response_ref["response"].state == SandboxState.PENDING_BUILD:
                await asyncio.sleep(1)
                response_ref["response"] = await self._sandbox_api.get_sandbox(response_ref["response"].id)

            try:
                await process_streaming_response(
                    url=follow_url,
                    headers=cast(dict[str, str], self._sandbox_api.api_client.default_headers),
                    on_chunk=lambda chunk: on_snapshot_create_logs(chunk.rstrip()),
                    should_terminate=should_terminate,
                    session=self._shared_session.session,
                )
            except Exception as stream_error:
                try:
                    refreshed = await self._sandbox_api.get_sandbox(response_ref["response"].id)
                except Exception:
                    raise stream_error from None
                if not _destroyed_by_lifecycle(refreshed):
                    raise
                response_ref["response"] = refreshed
            response = response_ref["response"]

        sandbox = AsyncSandbox(
            await self._ensure_toolbox_proxy_url(response),
            self._toolbox_api_client,
            self._sandbox_api,
            validated_language.value,
            self._subscription_manager,
            self._pool_tracker,
            analytics_api_url_provider=self._get_analytics_api_url,
        )

        if sandbox.state != SandboxState.STARTED:
            # Wait for sandbox to start. This method already handles a timeout,
            # so we don't need to pass one to internal methods.
            await sandbox.wait_for_sandbox_start(timeout=0)

        return sandbox

    @with_instrumentation()
    async def delete(self, sandbox: AsyncSandbox, timeout: float = 60, wait: bool = False) -> None:
        """Requests deletion of a Sandbox and returns without waiting for it to be destroyed, unless ``wait`` is True.

        By default returns as soon as the deletion request is accepted, so the Sandbox can still be
        returned by ``get()`` and ``list()`` for a short time. Pass ``wait=True`` to block until the
        Sandbox reaches the 'destroyed' state.

        Args:
            sandbox (Sandbox): The Sandbox instance to delete.
            timeout (float): Timeout (in seconds) for the request and, when ``wait``
                is True, for reaching 'destroyed'. 0 means no timeout. Default is 60 seconds.
            wait (bool): If True, wait until the Sandbox is destroyed. Defaults to False.

        Raises:
            DaytonaError: If sandbox fails to delete or times out

        Example:
            ```python
            sandbox = await daytona.create()
            # ... use sandbox ...
            await daytona.delete(sandbox)  # Returns once the deletion request is accepted
            # Or, to return once the Sandbox is destroyed:
            # await daytona.delete(sandbox, wait=True)
            ```
        """
        _ = await sandbox.delete(timeout, wait=wait)

    @intercept_errors(message_prefix="Failed to get sandbox: ")
    @with_instrumentation()
    async def get(self, sandbox_id_or_name: str, request_timeout: float | None = None) -> AsyncSandbox:
        """Gets a Sandbox by its ID or name.

        Args:
            sandbox_id_or_name (str): The ID or name of the Sandbox to retrieve.
            request_timeout (float | None): Optional client-side request timeout in seconds. Client-side
                only. It bounds how long the SDK waits for the HTTP response and does not cancel
                the operation on the server. Positive values under 1 second are rounded up to 1
                second; 0 disables the client-side timeout and negative values are rejected.

        Returns:
            Sandbox: The Sandbox instance.

        Raises:
            DaytonaError: If sandbox_id_or_name is not provided.

        Example:
            ```python
            sandbox = await daytona.get("my-sandbox-id-or-name")
            print(sandbox.state)
            ```
        """
        if not sandbox_id_or_name:
            raise DaytonaValidationError("sandbox_id_or_name is required")

        # Get the sandbox instance
        sandbox_instance = await self._sandbox_api.get_sandbox(
            sandbox_id_or_name, _request_timeout=http_timeout(request_timeout)
        )
        language = self._validate_language_label(sandbox_instance.labels.get(CODE_TOOLBOX_LANGUAGE_LABEL)).value
        return AsyncSandbox(
            sandbox_instance,
            self._toolbox_api_client,
            self._sandbox_api,
            language,
            self._subscription_manager,
            self._pool_tracker,
            analytics_api_url_provider=self._get_analytics_api_url,
        )

    @intercept_errors(message_prefix="Failed to list sandboxes: ")
    @with_instrumentation()
    async def list(
        self,
        query: ListSandboxesQuery | None = None,
        request_timeout: float | None = None,
    ) -> AsyncIterator[AsyncSandbox]:
        """Iterates over Sandboxes matching the given query.

        The iterator fetches each multi-node GPU sandbox’s node details in one additional request as it is yielded.
        A gang deleted between listing and fetching its node details is skipped.

        Args:
            query: Optional filters, sorting, and per-page size.
            request_timeout (float | None): Optional client-side request timeout in seconds. Client-side
                only. It bounds how long the SDK waits for the HTTP response and does not cancel
                the operation on the server. Positive values under 1 second are rounded up to 1
                second; 0 disables the client-side timeout and negative values are rejected.

        Yields:
            AsyncSandbox: Each Sandbox matching the query.

        Example:
            ```python
            from daytona import ListSandboxesQuery

            async for sandbox in daytona.list(ListSandboxesQuery(labels={"env": "dev"})):
                print(sandbox.id)
            ```
        """
        q = query or ListSandboxesQuery()

        if q.limit is not None and q.limit < 1:
            raise DaytonaValidationError("limit must be a positive integer")

        cursor: str | None = None
        first_page = True

        while first_page or cursor:
            first_page = False
            response = await self._fetch_sandbox_page(q, cursor, request_timeout)
            for sandbox in response.items:
                # SandboxListItem intentionally omits internal member rows.
                # This release uses whole 8-GPU nodes, so gangs have more than 8 GPUs.
                # Hydrate those heads without adding a GET for ordinary sandboxes.
                try:
                    sandbox_with_nodes = (
                        await self._sandbox_api.get_sandbox(
                            sandbox.id,
                            _request_timeout=http_timeout(request_timeout),
                        )
                        if sandbox.gpu > 8
                        else sandbox
                    )
                except (NotFoundException, DaytonaNotFoundError):
                    # A listed gang may be deleted before its hydration GET.
                    continue
                language = self._validate_language_label(
                    sandbox_with_nodes.labels.get(CODE_TOOLBOX_LANGUAGE_LABEL)
                ).value
                yield AsyncSandbox(
                    await self._ensure_toolbox_proxy_url(sandbox_with_nodes),
                    self._toolbox_api_client,
                    self._sandbox_api,
                    language,
                    self._subscription_manager,
                    self._pool_tracker,
                    analytics_api_url_provider=self._get_analytics_api_url,
                )
            cursor = response.next_cursor or None

    @with_instrumentation(name="AsyncDaytona.list.fetch_page")
    async def _fetch_sandbox_page(
        self, q: ListSandboxesQuery, cursor: str | None, request_timeout: float | None = None
    ):
        """Fetches a single page of sandboxes. Each call is one OTEL span."""
        # The shared ListSandboxesQuery is typed against the sync api-client
        # enums; the async api-client expects its own copies of those enums.
        # The wire values are identical, so we convert by string value.
        states = [SandboxState(s.value) for s in q.states] if q.states is not None else None
        sort = SandboxListSortField(q.sort.value) if q.sort is not None else None
        order = SandboxListSortDirection(q.order.value) if q.order is not None else None
        return await self._sandbox_api.list_sandboxes(
            labels=json.dumps(q.labels) if q.labels else None,
            cursor=cursor,
            limit=q.limit,
            id=q.id,
            name=q.name,
            states=states,
            snapshots=q.snapshots,
            region_ids=q.targets,
            min_cpu=q.min_cpu,
            max_cpu=q.max_cpu,
            min_memory_gi_b=q.min_memory_gib,
            max_memory_gi_b=q.max_memory_gib,
            min_disk_gi_b=q.min_disk_gib,
            max_disk_gi_b=q.max_disk_gib,
            is_public=q.is_public,
            is_recoverable=q.is_recoverable,
            created_at_after=q.created_at_after,
            created_at_before=q.created_at_before,
            last_event_after=q.last_activity_after,
            last_event_before=q.last_activity_before,
            auto_destroy_at_after=q.auto_destroy_at_after,
            auto_destroy_at_before=q.auto_destroy_at_before,
            sort=sort,
            order=order,
            _request_timeout=http_timeout(request_timeout),
        )

    def _validate_language_label(self, language: str | None = None) -> CodeLanguage:
        """Validates and normalizes the language label.

        Args:
            language (str | None): The language label to validate.

        Returns:
            CodeLanguage: The validated language, defaults to "python" if None

        Raises:
            DaytonaError: If the language is not supported.
        """
        if not language:
            return CodeLanguage.PYTHON

        enum_language = to_enum(CodeLanguage, language)
        if enum_language is None:
            raise DaytonaValidationError(f"Invalid {CODE_TOOLBOX_LANGUAGE_LABEL}: {language}")
        return enum_language

    @overload
    async def _ensure_toolbox_proxy_url(self, sandbox: SandboxDto) -> SandboxDto: ...

    @overload
    async def _ensure_toolbox_proxy_url(self, sandbox: SandboxListItem) -> SandboxListItem: ...

    async def _ensure_toolbox_proxy_url(self, sandbox: SandboxDto | SandboxListItem) -> SandboxDto | SandboxListItem:
        if sandbox.toolbox_proxy_url:
            return sandbox

        proxy_url = await self._sandbox_api.get_toolbox_proxy_url(sandbox.id)
        sandbox.toolbox_proxy_url = proxy_url.url
        return sandbox

    @with_instrumentation()
    async def start(self, sandbox: AsyncSandbox, timeout: float = 60) -> None:
        """Starts a Sandbox and waits for it to be ready.

        Resuming a Windows or Linux VM Sandbox can take minutes, longer than the
        default 60-second timeout. Pass a longer timeout for VM Sandboxes.

        Args:
            sandbox (Sandbox): The Sandbox to start.
            timeout (float): Optional timeout in seconds to wait for the Sandbox to start.
                0 means no timeout. Default is 60 seconds.

        Raises:
            DaytonaError: If timeout is negative; If Sandbox fails to start or times out

        Example:
            ```python
            sandbox = await daytona.get("my-sandbox-id")
            await daytona.start(sandbox, timeout=300)  # VM Sandboxes can take minutes to resume
            ```
        """
        await sandbox.start(timeout)

    @with_instrumentation()
    async def stop(self, sandbox: AsyncSandbox, timeout: float = 60) -> None:
        """Stops a Sandbox and waits for it to be stopped.

        Args:
            sandbox (Sandbox): The sandbox to stop
            timeout (float): Optional timeout (in seconds) for sandbox stop.
                0 means no timeout. Default is 60 seconds.

        Raises:
            DaytonaError: If timeout is negative; If Sandbox fails to stop or times out
        """
        await sandbox.stop(timeout)

    def _clone_api_client_to_toolbox_api_client(self) -> ToolboxApiClient:
        """Build a toolbox ApiClient that shares the main client's configuration.

        The toolbox client's host is left empty so ``ToolboxApiClientProxy`` can
        inject the per-sandbox URL. Both clients are attached to ``_shared_session``
        so they end up using the same aiohttp.ClientSession.
        """
        assert isinstance(self._api_client.configuration, Configuration)
        config = deepcopy(self._api_client.configuration)
        config.host = ""
        toolbox_api_client = ToolboxApiClient(config)
        toolbox_api_client.default_headers = deepcopy(cast(dict[str, str], self._api_client.default_headers))

        return toolbox_api_client
