# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import asyncio
import json
import threading
import time
import warnings
from collections.abc import Iterator
from copy import deepcopy
from importlib.metadata import version
from typing import Callable, cast, overload

import httpx
from opentelemetry import trace
from opentelemetry.exporter.otlp.proto.http.trace_exporter import OTLPSpanExporter
from opentelemetry.instrumentation.aiohttp_client import AioHttpClientInstrumentor
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor
from opentelemetry.semconv.attributes import service_attributes

from daytona_api_client import ApiClient, ConfigApi, Configuration, CreateBuildInfo, CreateSandbox
from daytona_api_client import GpuType as SyncGpuType
from daytona_api_client import ObjectStorageApi
from daytona_api_client import Sandbox as SandboxDto
from daytona_api_client import SandboxApi, SandboxState, SandboxVolume, SecretApi, SnapshotsApi
from daytona_api_client import VolumesApi as VolumesApi
from daytona_api_client import WarmPoolsApi
from daytona_api_client.exceptions import NotFoundException
from daytona_toolbox_api_client import ApiClient as ToolboxApiClient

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
from ..internal.event_dispatcher import SyncEventDispatcher
from ..internal.event_subscription_manager import SyncEventSubscriptionManager
from ..internal.http_client import build_sync_http_client
from ..internal.urllib3_retry import RemoteDisconnectedRetry
from .sandbox import Sandbox
from .secret import SecretService
from .snapshot import SnapshotService
from .volume import VolumeService
from .warm_pool import WarmPoolService


def _destroyed_by_lifecycle(sandbox: SandboxDto) -> bool:
    return sandbox.state == SandboxState.DESTROYED and bool(sandbox.queue_timed_out_at or sandbox.spot_evicted_at)


class Daytona:
    """Main class for interacting with the Daytona API.

    This class provides methods to create, manage, and interact with Daytona Sandboxes.
    It can be initialized either with explicit configuration or using environment variables.

    Attributes:
        volume (VolumeService): Service for managing volumes.
        snapshot (SnapshotService): Service for managing snapshots.
        secret (SecretService): Service for managing secrets.
        warm_pool (WarmPoolService): Service for managing warm pools.

    Example:
        Using environment variables:
        ```python
        daytona = Daytona()  # Uses DAYTONA_API_KEY, DAYTONA_API_URL
        sandbox = daytona.create()
        ```

        Using explicit configuration:
        ```python
        config = DaytonaConfig(
            api_key="your-api-key",
            api_url="https://your-api.com",
            target="us"
        )
        daytona = Daytona(config)
        sandbox = daytona.create()
        ```

        Using OpenTelemetry tracing:
        ```python
        config = DaytonaConfig(
            api_key="your-api-key",
            experimental={"otelEnabled": True}  # Enable OpenTelemetry tracing through experimental config
        )
        async with Daytona(config) as daytona:
            sandbox = daytona.create()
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
    _event_dispatcher: SyncEventDispatcher | None = None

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
            daytona1 = Daytona()

            # Using explicit configuration
            config = DaytonaConfig(
                api_key="your-api-key",
                api_url="https://your-api.com",
                target="us"
            )
            daytona2 = Daytona(config)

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
        # When None, keep urllib3 default (cpu_count * 5) — unlike aiohttp,
        # urllib3 treats None as maxsize=1 which would hurt performance.
        pool_size = config.connection_pool_maxsize if config else 250
        if pool_size is not None:
            configuration.connection_pool_maxsize = pool_size
        self._api_client: ApiClient = ApiClient(configuration)
        self._api_client.default_headers["Authorization"] = f"Bearer {self._api_key or self._jwt_token}"
        self._api_client.default_headers["X-Daytona-Source"] = "sdk-python"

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
        self._api_client.user_agent = f"sdk-python/{sdk_version}"

        if not self._api_key:
            if not self._organization_id:
                raise DaytonaAuthenticationError(
                    "DAYTONA_ORGANIZATION_ID is required when authenticating with DAYTONA_JWT_TOKEN."
                    + " It can also be provided via DaytonaConfig."
                )
            self._api_client.default_headers["X-Daytona-Organization-ID"] = self._organization_id

        # Shared pooled client for file-transfer paths; honors connection_pool_maxsize.
        # build_sync_http_client installs a finalizer on the client itself, so the
        # pool is closed when the last reference (this Daytona or any Sandbox it
        # produced) goes away.
        self._http_client: httpx.Client = build_sync_http_client(pool_size)

        # Initialize API clients with the api_client instance
        self._sandbox_api: SandboxApi = SandboxApi(self._api_client)
        self._object_storage_api: ObjectStorageApi = ObjectStorageApi(self._api_client)
        self._config_api: ConfigApi = ConfigApi(self._api_client)
        self._analytics_api_url: str | None = None
        self._analytics_api_url_fetched: bool = False
        self._analytics_api_url_lock: threading.Lock = threading.Lock()
        self._toolbox_api_client: ToolboxApiClient = self._clone_api_client_to_toolbox_api_client()

        # Initialize services
        self.volume: VolumeService = VolumeService(VolumesApi(self._api_client))
        self.snapshot: SnapshotService = SnapshotService(
            SnapshotsApi(self._api_client), self._object_storage_api, self._target
        )
        self.secret: SecretService = SecretService(SecretApi(self._api_client))
        self.warm_pool: WarmPoolService = WarmPoolService(WarmPoolsApi(self._api_client))

        env = env_reader or DaytonaEnvReader()
        use_deprecated_polling = resolve_bool_flag(
            config.use_deprecated_polling if config else None,
            env.get("DAYTONA_USE_DEPRECATED_POLLING"),
        )

        if use_deprecated_polling:
            _polling_msg = (
                "Polling-only mode (use_deprecated_polling / DAYTONA_USE_DEPRECATED_POLLING)"
                " is deprecated and will be removed in a future release."
            )
            warnings.warn(_polling_msg, DeprecationWarning, stacklevel=2)

        if not use_deprecated_polling:
            self._event_dispatcher = SyncEventDispatcher(
                self._api_url,
                self._api_key or self._jwt_token or "",
                self._organization_id,
                "sdk-python",
                sdk_version,
            )
            # The event connection opens lazily, when a wait for a sandbox state first needs it.

        self._subscription_manager: SyncEventSubscriptionManager = SyncEventSubscriptionManager(self._event_dispatcher)

        # Initialize OpenTelemetry if enabled
        otel_enabled = (
            (config and config.otel_enabled)
            or (config and config._experimental and config._experimental.get("otelEnabled"))
            or env.get("DAYTONA_OTEL_ENABLED") == "true"
            or env.get("DAYTONA_EXPERIMENTAL_OTEL_ENABLED") == "true"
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

    def _get_analytics_api_url(self) -> str | None:
        """Resolves the deployment's Analytics API URL via ``/config``, cached for the client's lifetime."""
        with self._analytics_api_url_lock:
            if not self._analytics_api_url_fetched:
                self._analytics_api_url = self._config_api.config_controller_get_config().analytics_api_url
                self._analytics_api_url_fetched = True
            return self._analytics_api_url

    @overload
    def create(
        self,
        params: CreateSandboxFromSnapshotParams | None = None,
        *,
        timeout: float = 60,
    ) -> Sandbox:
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
            sandbox = daytona.create()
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
            sandbox = daytona.create(params, timeout=40)
            ```
        """

    @overload
    def create(
        self,
        params: CreateSandboxFromImageParams | None = None,
        *,
        timeout: float = 60,
        on_snapshot_create_logs: Callable[[str], None] | None = None,
    ) -> Sandbox:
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
            sandbox = daytona.create(CreateSandboxFromImageParams(image="debian:12.9"))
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
            sandbox = daytona.create(
                params,
                timeout=40,
                on_snapshot_create_logs=lambda chunk: print(chunk, end=""),
            )
            ```
        """

    @with_instrumentation()
    def create(
        self,
        params: CreateSandboxFromSnapshotParams | CreateSandboxFromImageParams | None = None,
        *,
        timeout: float = 60,
        on_snapshot_create_logs: Callable[[str], None] | None = None,
    ) -> Sandbox:
        # If no params provided, create default params for Python
        if not params:
            params = CreateSandboxFromSnapshotParams(language=self.default_language)
        elif not params.language:
            params.language = self.default_language

        created: list[str] = []
        try:
            return self._create(
                params, timeout=timeout, on_snapshot_create_logs=on_snapshot_create_logs, created=created
            )
        except DaytonaTimeoutError as e:
            # A queue timeout means the API already destroyed the sandbox.
            if created and not isinstance(e, DaytonaQueueTimeoutError):
                e._attach_sandbox_id(created[0])
            raise

    @intercept_errors(message_prefix="Failed to create sandbox: ")
    @with_timeout(name="create")
    def _create(
        self,
        params: CreateSandboxFromSnapshotParams | CreateSandboxFromImageParams,
        *,
        timeout: float = 60,
        on_snapshot_create_logs: Callable[[str], None] | None = None,
        created: list[str] | None = None,
    ) -> Sandbox:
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
                context_hashes = SnapshotService.process_image_context(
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
                    gpu_types = (
                        params.resources.gpu_type
                        if isinstance(params.resources.gpu_type, list)
                        else [params.resources.gpu_type]
                    )
                    sandbox_data.gpu_type = [SyncGpuType(t.value) for t in gpu_types]

        response = self._sandbox_api.create_sandbox(sandbox_data, _request_timeout=http_timeout(timeout))
        if created is not None:
            # The sandbox exists from here on, so a timeout must tell the caller which one it was.
            created.append(response.id)

        if response.state == SandboxState.PENDING_BUILD and on_snapshot_create_logs:
            build_logs_url = (self._sandbox_api.get_build_logs_url(response.id)).url
            # Checked before the build wait, and outside the stream's error handling below.
            follow_url = build_logs_follow_url(build_logs_url, api_url_of(self._sandbox_api), response.id)

            response_ref = {"response": response}

            def should_terminate():
                response_ref["response"] = self._sandbox_api.get_sandbox(response_ref["response"].id)
                return response_ref["response"].state in [
                    SandboxState.STARTED,
                    SandboxState.STARTING,
                    SandboxState.ERROR,
                    SandboxState.BUILD_FAILED,
                    SandboxState.DESTROYED,
                ]

            while response_ref["response"].state == SandboxState.PENDING_BUILD:
                time.sleep(1)
                response_ref["response"] = self._sandbox_api.get_sandbox(response_ref["response"].id)

            try:
                asyncio.run(
                    process_streaming_response(
                        url=follow_url,
                        headers=cast(dict[str, str], self._sandbox_api.api_client.default_headers),
                        on_chunk=lambda chunk: on_snapshot_create_logs(chunk.rstrip()),
                        should_terminate=should_terminate,
                    )
                )
            except Exception as stream_error:
                try:
                    refreshed = self._sandbox_api.get_sandbox(response_ref["response"].id)
                except Exception:
                    raise stream_error from None
                if not _destroyed_by_lifecycle(refreshed):
                    raise
                response_ref["response"] = refreshed
            response = response_ref["response"]

        sandbox = Sandbox(
            response,
            self._toolbox_api_client,
            self._sandbox_api,
            validated_language.value,
            subscription_manager=self._subscription_manager,
            http_client=self._http_client,
            analytics_api_url_provider=self._get_analytics_api_url,
        )

        if sandbox.state != SandboxState.STARTED:
            # Wait for sandbox to start. This method already handles a timeout,
            # so we don't need to pass one to internal methods.
            sandbox.wait_for_sandbox_start(timeout=0)

        return sandbox

    @with_instrumentation()
    def delete(self, sandbox: Sandbox, timeout: float = 60, wait: bool = False) -> None:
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
            sandbox = daytona.create()
            # ... use sandbox ...
            daytona.delete(sandbox)  # Returns once the deletion request is accepted
            # Or, to return once the Sandbox is destroyed:
            # daytona.delete(sandbox, wait=True)
            ```
        """
        return sandbox.delete(timeout, wait=wait)

    @intercept_errors(message_prefix="Failed to get sandbox: ")
    @with_instrumentation()
    def get(self, sandbox_id_or_name: str, request_timeout: float | None = None) -> Sandbox:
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
            sandbox = daytona.get("my-sandbox-id-or-name")
            print(sandbox.state)
            ```
        """
        if not sandbox_id_or_name:
            raise DaytonaValidationError("sandbox_id_or_name is required")

        # Get the sandbox instance
        sandbox_instance = self._sandbox_api.get_sandbox(
            sandbox_id_or_name, _request_timeout=http_timeout(request_timeout)
        )
        language = self._validate_language_label(sandbox_instance.labels.get(CODE_TOOLBOX_LANGUAGE_LABEL)).value
        return Sandbox(
            sandbox_instance,
            self._toolbox_api_client,
            self._sandbox_api,
            language,
            subscription_manager=self._subscription_manager,
            http_client=self._http_client,
            analytics_api_url_provider=self._get_analytics_api_url,
        )

    @intercept_errors(message_prefix="Failed to list sandboxes: ")
    @with_instrumentation()
    def list(
        self,
        query: ListSandboxesQuery | None = None,
        request_timeout: float | None = None,
    ) -> Iterator[Sandbox]:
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
            Sandbox: Each Sandbox matching the query.

        Example:
            ```python
            from daytona import ListSandboxesQuery

            for sandbox in daytona.list(ListSandboxesQuery(labels={"env": "dev"})):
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
            response = self._fetch_sandbox_page(q, cursor, request_timeout)
            for sandbox in response.items:
                # SandboxListItem intentionally omits internal member rows.
                # This release uses whole 8-GPU nodes, so gangs have more than 8 GPUs.
                # Hydrate those heads without adding a GET for ordinary sandboxes.
                try:
                    sandbox_with_nodes = (
                        self._sandbox_api.get_sandbox(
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
                yield Sandbox(
                    sandbox_with_nodes,
                    self._toolbox_api_client,
                    self._sandbox_api,
                    language,
                    subscription_manager=self._subscription_manager,
                    http_client=self._http_client,
                    analytics_api_url_provider=self._get_analytics_api_url,
                )
            cursor = response.next_cursor or None

    @with_instrumentation(name="Daytona.list.fetch_page")
    def _fetch_sandbox_page(self, q: ListSandboxesQuery, cursor: str | None, request_timeout: float | None = None):
        """Fetches a single page of sandboxes. Each call is one OTEL span."""
        return self._sandbox_api.list_sandboxes(
            labels=json.dumps(q.labels) if q.labels else None,
            cursor=cursor,
            limit=q.limit,
            id=q.id,
            name=q.name,
            states=q.states,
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
            sort=q.sort,
            order=q.order,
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

    @with_instrumentation()
    def start(self, sandbox: Sandbox, timeout: float = 60) -> None:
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
            sandbox = daytona.get("my-sandbox-id")
            daytona.start(sandbox, timeout=300)  # VM Sandboxes can take minutes to resume
            ```
        """
        sandbox.start(timeout)

    @with_instrumentation()
    def stop(self, sandbox: Sandbox, timeout: float = 60) -> None:
        """Stops a Sandbox and waits for it to be stopped.

        Args:
            sandbox (Sandbox): The sandbox to stop
            timeout (float): Optional timeout (in seconds) for sandbox stop.
                0 means no timeout. Default is 60 seconds.

        Raises:
            DaytonaError: If timeout is negative; If Sandbox fails to stop or times out
        """
        sandbox.stop(timeout)

    def _clone_api_client_to_toolbox_api_client(self) -> ToolboxApiClient:
        """Creates the toolbox API client from the main API client with empty host.

        Returns:
            ToolboxApiClient: The toolbox API client.
        """
        assert isinstance(self._api_client.configuration, Configuration)
        config = deepcopy(self._api_client.configuration)
        config.host = ""
        # Retry only on RemoteDisconnected (stale pool connections).
        # The daemon may close idle connections; urllib3 would normally not retry
        # POST, causing RemoteDisconnected to propagate. Using a targeted subclass
        # (instead of urllib3.Retry with allowed_methods=None) avoids also retrying
        # IncompleteRead, where the server already started processing and sending a
        # response — retrying that would execute the operation a second time.
        config.retries = RemoteDisconnectedRetry(total=3, raise_on_status=False)
        toolbox_api_client = ToolboxApiClient(config)
        toolbox_api_client.default_headers = deepcopy(cast(dict[str, str], self._api_client.default_headers))

        return toolbox_api_client
