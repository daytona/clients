# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import math
import uuid
from collections.abc import Sequence as SequenceABC
from typing import (
    AsyncIterator,
    Callable,
    Dict,
    Literal,
    Mapping,
    Optional,
    Sequence,
    Tuple,
    TypeVar,
    Union,
)

import anyio

from . import _clock
from ._api_core import (
    REGISTRY_SET_KINDS,
    expect_create_image_resp,
    expect_image,
    expect_image_builds_page,
    expect_images_page,
    expect_list_reservations_resp,
    expect_list_secrets_resp,
    expect_list_snapshots_resp,
    expect_list_volumes_resp,
    expect_mac_catalog,
    expect_mac_models,
    expect_registry,
    expect_registry_page,
    expect_secret,
    expect_snapshot,
    expect_volume,
    mac_resources_from_wire,
    secret_from_wire,
)
from ._build_budget import BuildQueueBudget
from ._context_upload import BuildContext, upload_build_context
from ._core import (
    INT32_MAX,
    MAX_SAFE_INTEGER,
    RequestSpec,
    TransportPayload,
    _comma_list,
    _expect_model_from_dict,
    builder_region,
    checked_seconds,
    enum_str,
    idempotency_key_text,
    image_options_body,
    image_request_headers,
    int32_field,
    json_object_from_mapping,
    optional_query_text,
    page_params,
    parse_search_page,
    parse_snapshot,
    path_segment,
    search_timestamp,
    set_builder_region,
    wait_budget_seconds,
)
from ._deprecations import warn_deprecated
from ._gen.api import MacReservation as MacReservationWire
from ._gen.api import MacReservationBatch as MacReservationBatchWire
from ._gen.api import MacReservationFeature as MacReservationFeatureWire
from ._gen.api import MacReservationListItem
from ._gen.api import MacReservationSoftware as MacReservationSoftwareWire
from ._gen.api import Volume as VolumeWire
from ._gen.api import VolumeType as VolumeTypeWire
from ._image_context import prepared_context
from ._image_pull import ImagePull
from ._pages import iter_pages
from ._read_retry import ReadRetry
from ._transition_retry import send_with_transition_retry
from ._transport import AsyncTransport
from .build_logs import BuildLogEventCallback, BuildLogFollowResult, BuildLogsCallback, follow_build_logs
from .errors import ClientTimeoutError, ConflictError, DaytonaError, NotFoundError, create_error
from .image import ImageBuilder
from .types import (
    IMAGE_REGION_DEPRECATION,
    BucketOptions,
    BuilderSandboxOptions,
    CpuArch,
    CreateReservationRenewalRequest,
    CreateReservationRequest,
    CreateReservationsBulkRequest,
    Image,
    ImageBuild,
    JsonObject,
    JsonValue,
    ListResult,
    MacCatalog,
    MacModel,
    MacReservation,
    MacReservationBatch,
    MacReservationEndReason,
    MacReservationFeature,
    MacReservationOrigin,
    MacReservationSoftware,
    MacReservationStatus,
    Registry,
    SearchOrder,
    SearchResult,
    SearchTimestamp,
    Secret,
    SecretSearchSort,
    SetRegistryKind,
    Snapshot,
    UpdateReservationRequest,
    Volume,
    VolumeSearchSort,
    VolumeSearchStatus,
    VolumeState,
    VolumeType,
)

_path = path_segment

# The types a create may name, from the contract.
_VOLUME_CREATE_TYPES: Tuple[str, ...] = tuple(
    str(member.value) for member in VolumeTypeWire if member.name != "UNKNOWN_DEFAULT_OPEN_API"
)
# The pauses before each read of a volume another caller created first (seconds,
# as TypeScript's VOLUME_CONFLICT_REREAD_DELAYS_MS).
_VOLUME_CONFLICT_REREAD_DELAYS: Tuple[float, ...] = (0.0, 0.05, 0.1, 0.2, 0.4)


def _additional_cursor_from_mapping(payload: Mapping[str, JsonValue]) -> Optional[str]:
    next_cursor = payload.get("next_cursor")
    if isinstance(next_cursor, str):
        return next_cursor
    camel_case_cursor = payload.get("nextCursor")
    return camel_case_cursor if isinstance(camel_case_cursor, str) else None


def _check_context_image_options(name: str | None, idle_expiry_seconds: int | None) -> None:
    if name is not None and idle_expiry_seconds is not None:
        raise create_error(
            "idle_expiry_seconds applies only to an anonymous image; omit name or idle_expiry_seconds",
            400,
            "BAD_REQUEST",
            "SDK",
        )


def _warn_image_region(region: str | None) -> None:
    if region is not None:
        warn_deprecated(IMAGE_REGION_DEPRECATION)


class AsyncImagesService:
    """Image build/pull/list namespace."""

    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport
        self._search_probe = _SearchProbe()

    async def follow_build_logs(
        self,
        image_id: str,
        /,
        *,
        on_logs: BuildLogsCallback,
        on_event: Optional[BuildLogEventCallback] = None,
        cursor: Optional[str] = None,
        timeout: Optional[float] = None,
    ) -> BuildLogFollowResult:
        """Observe a submitted image build, by the image's ID or name.
        ``timeout`` is the observation budget in seconds (not an execution
        TTL); omitted, ``0`` or a value above about 24.8 days adds no deadline.

        ``"search"`` cannot be followed by name (``GET /images/search`` is the
        search route): it raises :class:`BadRequestError` before any request;
        follow such an image by its ID.
        """
        _refuse_search_name(image_id, "image")
        return await follow_build_logs(
            self._transport,
            f"/images/{_path(image_id, 'image_id')}/build-logs-url",
            on_logs=on_logs,
            on_event=on_event,
            cursor=cursor,
            timeout=timeout,
        )

    async def build(
        self,
        builder: ImageBuilder,
        /,
        *,
        name: Optional[str] = None,
        idle_expiry_seconds: Optional[int] = None,
        region: Optional[str] = None,
        builder_sandbox: Optional[BuilderSandboxOptions] = None,
        cpu_arch: Optional[CpuArch] = None,
        create_timeout_seconds: Optional[int] = None,
    ) -> Image:
        """Build (or import) an image from an :class:`ImageBuilder` declaration.

        The builder is the only way to say WHAT to build — ``ImageBuilder.
        from_dockerfile(...)``, ``.from_registry(...)``, or the fluent
        ``.run_commands`` / ``.env`` / ``.workdir`` chain — in both SDKs
        (parity with TypeScript's ``images.build(builder, options)``). ``name``
        omitted makes the image anonymous; ``idle_expiry_seconds`` is then its
        idle-retention window — deleted once that long has passed without a
        sandbox being created from it (every create restarts the clock);
        omitted ⇒ the maximum retention supported by the API. A ``name`` may
        not start with a resource id prefix (``img_``, ``snap_``, ``sbx_``,
        ``vol_``, ``fn_``; :class:`ImageNameReservedError`). A name that already
        exists for different content or import options raises
        :class:`ImageNameTakenError` and changes nothing; an identical named
        import returns the existing image (a failed one is imported again).
        ``builder_sandbox={"region": "<region>"}`` chooses the region the
        build runs in. It follows create's rule: omitted, blank or ``local``
        (any case, any surrounding whitespace) uses the project's default
        region, and any other value must be printable ASCII with no leading or
        trailing whitespace. ``region`` is deprecated: it is the same option
        under its older name and warns with ``FutureWarning``; naming two
        different regions raises :class:`BadRequestError` before any request.
        The submission is an ordinary request, bounded by the client's request
        timeout; it returns without waiting for the build
        (``get(image.id, wait="ready")``).
        Local files recorded by the builder are read at build time, archived
        deterministically and uploaded as a build context before submission.
        Each upload part fails once no bytes move for the client's request
        timeout (``0``: never); each completion attempt uses the greater of
        that timeout and 600 seconds (``0``: no bound). No total deadline
        bounds the upload.
        With local files, ``name`` and ``idle_expiry_seconds`` cannot be
        combined: idle expiry applies only to anonymous images.
        A submission that would start a new Dockerfile build raises
        :class:`OrgSuspendedError` for a suspended organization and
        :class:`ProjectBudgetExceededError` for a project at its monthly budget.
        A bare registry builder (``ImageBuilder.from_registry(...)`` with no
        further steps) is an import, which starts no build and is not refused.

        A build waits for a builder (status ``queued``, then ``pending``) before
        it starts (``building``). ``create_timeout_seconds`` bounds that wait on
        the server (``-1`` the maximum; omitted, the server's default of one
        day); it is sent only when passed. A build no builder started in time
        ends ``failed`` with ``error`` ``"queue_timed_out"``. Once started, the
        build's own limits apply. The image reports ``build_started_at`` and
        ``queue_wait_seconds`` once a builder starts it.
        """
        if not isinstance(builder, ImageBuilder):
            raise create_error(
                "images.build() takes an ImageBuilder (ImageBuilder.from_dockerfile(...), "
                ".from_registry(...)); it does not accept a raw dockerfile string",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        resolved_builder = builder
        body = image_options_body(
            name=name,
            idle_expiry_seconds=idle_expiry_seconds,
            region=region,
            builder_sandbox=builder_sandbox,
            cpu_arch=cpu_arch,
        )
        # Read once: the caller may change the dict while the files are archived.
        selected_region = builder_region(region, builder_sandbox)
        _add_create_timeout(body, create_timeout_seconds)
        _warn_image_region(region)
        headers = image_request_headers(region)
        if resolved_builder._local_sources:
            # Validate the upload-only restriction before reading local files.
            _check_context_image_options(name, idle_expiry_seconds)
            async with prepared_context(resolved_builder, "Dockerfile") as context:
                return await self._build_archive(
                    context, body, dockerfile="Dockerfile", region=selected_region, headers=headers
                )
        source, rendered_dockerfile = resolved_builder._request_source()
        if source is not None:
            body["source"] = source
        if rendered_dockerfile is not None:
            body["dockerfile"] = rendered_dockerfile
        created = expect_create_image_resp(
            await self._transport.send(RequestSpec("POST", "/images", json_body=body, headers=headers))
        )
        return await self.get(created.id)

    async def _build_archive(
        self,
        archive: BuildContext,
        body: JsonObject,
        *,
        dockerfile: str,
        region: Optional[str],
        headers: Dict[str, str],
        timeout: Optional[float] = None,
    ) -> Image:
        """Upload a prepared archive and submit ``body`` as its build."""
        upload_id, upload_region = await upload_build_context(
            self._transport, archive, dockerfile=dockerfile, region=region
        )
        body["context_upload_id"] = upload_id
        # The build must name the region the upload was verified in.
        set_builder_region(body, upload_region)
        created = expect_create_image_resp(
            await self._transport.send(
                RequestSpec("POST", "/images", json_body=body, timeout=timeout, headers=headers)
            )
        )
        return await self.get(created.id)

    async def _wait_for_build(self, image: Image, timeout: float, queue_budget: BuildQueueBudget) -> Image:
        return await _get_artifact(
            self._transport,
            f"/images/{_path(image.id, 'image_id')}",
            "ready",
            timeout,
            expect_image,
            lambda result: result.status,
            pending_budget=queue_budget if image.status in _AWAITING_BUILDER else None,
        )

    async def build_from_context(
        self,
        context: BuildContext,
        /,
        *,
        dockerfile: str = "Dockerfile",
        name: Optional[str] = None,
        idle_expiry_seconds: Optional[int] = None,
        region: Optional[str] = None,
        builder_sandbox: Optional[BuilderSandboxOptions] = None,
        cpu_arch: Optional[CpuArch] = None,
        timeout: Optional[float] = None,
        create_timeout_seconds: Optional[int] = None,
    ) -> Image:
        """Build an image from a directory or a build-context tar archive.

        ``context`` is a directory path, archive bytes or the path of a ``.tar``
        file, up to 1 GiB; ``dockerfile`` is the Dockerfile's path inside it.
        Directories are archived deterministically with BuildKit ignore rules:
        ``<dockerfile>.dockerignore`` takes precedence over ``.dockerignore``.
        The Dockerfile and the ignore files are always included. The archive
        is uploaded straight to storage in parts and verified by the API
        before the build starts; an identical archive the project already
        uploaded is reused without uploading it again. The other arguments
        are those of :meth:`build` (such as
        ``builder_sandbox={"region": "<region>"}``). ``name`` and
        ``idle_expiry_seconds`` cannot be combined: idle expiry applies only to
        anonymous images.
        ``timeout`` bounds the build request that follows the upload, in
        seconds, replacing the client's request timeout for it; ``0``, or a
        value above about 24.8 days, is no limit. The upload keeps its own
        bounds. Returns as soon as the build is submitted; wait with
        :meth:`get` (``wait="ready"``). A suspended organization or a project
        at its monthly budget refuses a new Dockerfile build, as in :meth:`build`.
        ``create_timeout_seconds`` bounds the build's wait for a builder, as in
        :meth:`build`.
        """
        # Options first, then the pair, then the timeout (TypeScript checks in
        # the same order), all before the upload.
        body = image_options_body(
            name=name,
            idle_expiry_seconds=idle_expiry_seconds,
            region=region,
            builder_sandbox=builder_sandbox,
            cpu_arch=cpu_arch,
        )
        # Read once: the caller may change the dict while the context is archived.
        selected_region = builder_region(region, builder_sandbox)
        _add_create_timeout(body, create_timeout_seconds)
        _warn_image_region(region)
        # The API refuses the pair only at the build.
        _check_context_image_options(name, idle_expiry_seconds)
        request_timeout = None if timeout is None else checked_seconds(timeout)
        # images.build() archives builders; here a context is bytes or a path.
        if isinstance(context, ImageBuilder):
            raise create_error(
                "build_from_context() takes the bytes or path of a build context; build an ImageBuilder with images.build()",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        async with prepared_context(context, dockerfile) as archive:
            return await self._build_archive(
                archive,
                body,
                dockerfile=dockerfile,
                region=selected_region,
                headers=image_request_headers(region),
                timeout=request_timeout,
            )

    async def pull(
        self,
        image: str,
        /,
        *,
        name: Optional[str] = None,
        idle_expiry_seconds: Optional[int] = None,
        region: Optional[str] = None,
        builder_sandbox: Optional[BuilderSandboxOptions] = None,
        cpu_arch: Optional[CpuArch] = None,
        wait: bool = True,
        timeout: Optional[float] = None,
        create_timeout_seconds: Optional[int] = None,
    ) -> Image:
        """Import a registry image, waiting until ready unless ``wait=False``.

        Takes the same image options as :meth:`build` (such as
        ``builder_sandbox={"region": "<region>"}``), ``create_timeout_seconds``
        included (the import's wait for a builder, sent only when passed). ``timeout`` is the
        total pull budget in seconds (submission and readiness); omitted,
        zero or a value above about 24.8 days waits without a deadline. The submission is also bounded by the
        client's request timeout. A failed import raises
        :class:`ImageBuildFailedError` with the server's recorded error, except
        one that no builder started in time (``error`` ``queue_timed_out``),
        which raises :class:`ImageBuildTimeoutError` with ``reason="queue_timed_out"``.
        """
        if not isinstance(wait, bool):
            raise create_error("wait must be a boolean", 400, "BAD_REQUEST", "SDK")
        source, _ = ImageBuilder.from_registry(image)._request_source()
        body: JsonObject = {
            "source": source,
            **image_options_body(
                name=name,
                idle_expiry_seconds=idle_expiry_seconds,
                region=region,
                builder_sandbox=builder_sandbox,
                cpu_arch=cpu_arch,
            ),
        }
        _add_create_timeout(body, create_timeout_seconds)
        _warn_image_region(region)
        budget = None if timeout is None else wait_budget_seconds(timeout) or None
        return await ImagePull(self._transport, budget).run(
            RequestSpec("POST", "/images", json_body=body, headers=image_request_headers(region)), wait=wait
        )

    async def get(
        self,
        image_id: str,
        /,
        *,
        wait: Literal["ready"] | None = None,
        timeout: Optional[float] = None,
    ) -> Image:
        """Fetch an image; ``wait="ready"`` waits for it to finish building.

        With a positive ``timeout`` (seconds) the wait repeats the server's
        long poll (each at most 60 s) until the image is ``ready``, ``failed``
        or ``error`` and returns it (check its status); a budget above the
        timer maximum waits without a deadline. A budget that runs out first
        raises :class:`RequestTimeoutError`. Without one (omitted or ``0``), a
        single long poll of the server's default length returns what the
        server reports.

        ``"search"`` cannot be looked up by name (``GET /images/search`` is the
        search route): it raises :class:`BadRequestError` before any request;
        read such an image by its ID.
        """
        _refuse_search_name(image_id, "image")
        return await _get_artifact(
            self._transport,
            f"/images/{_path(image_id, 'image_id')}",
            wait,
            timeout,
            expect_image,
            lambda image: image.status,
        )

    async def promote(self, image_id: str, name: str, /) -> Image:
        """Name an ANONYMOUS image, making it permanent (``PATCH /images/{id}``).

        Promotion only: an image that already has a name answers 409 — renaming
        a named image is not offered (sandboxes reference images by id, so a
        rename would silently relabel every sandbox created from it). A name
        that already exists raises :class:`ImageNameTakenError`; a reserved
        prefix (``img_``, ``snap_``, ``sbx_``, ``vol_``, ``fn_``) raises
        :class:`ImageNameReservedError`.

        The image is then read again by the id the promotion answered with, so
        the result reports the image's current state, as :meth:`get` does. The
        name is applied once the promotion succeeds; a failed read afterwards
        raises its error.
        """
        path = f"/images/{_path(image_id, 'image_id')}"
        if not isinstance(name, str) or not name.strip():
            raise create_error("name must be a non-empty string", 400, "BAD_REQUEST", "SDK")
        promoted = expect_image(
            await self._transport.send(RequestSpec("PATCH", path, json_body={"name": name}))
        )
        # By id: the caller's value may be a name (even "search", which get() refuses).
        return expect_image(
            await self._transport.send(
                RequestSpec("GET", f"/images/{_path(promoted.id, 'image response id')}")
            )
        )

    async def delete(self, image_id: str, /) -> None:
        """Delete an image by id or name.

        While the only sandboxes still using the image are being deleted, the
        API refuses with 409 ``SANDBOX_TRANSITION_IN_PROGRESS``, which this
        method retries for up to 30 seconds (honouring its retry hint), or, on
        an API that does not send that code for deletes yet, a plain
        ``CONFLICT``. A plain ``CONFLICT``, which is also the answer while a
        live sandbox still uses the image, raises :class:`ConflictError` at
        once; right after deleting a sandbox, retry it after a moment.
        """
        await send_with_transition_retry(
            self._transport, RequestSpec("DELETE", f"/images/{_path(image_id, 'image_id')}")
        )

    async def list(
        self,
        *,
        anonymous: bool = False,
        sandbox_id: Optional[str] = None,
        name: Optional[str] = None,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
        platform: Optional[Literal["true", "false", "any"]] = None,
    ) -> ListResult[Image]:
        """List images, one page.

        Reads ``GET /images/search`` (every region, eventually consistent: an
        image you just created may be missing until the index catches up; :meth:`get`
        reads it at once) and, on a deployment without search, ``GET /images``.

        ``platform`` picks the shared images the platform publishes to every
        project of the deployment: ``"false"`` (the server default) lists the
        project's own images, ``"true"`` lists only the non-deprecated
        platform images (the default one, if the deployment has one, carries
        ``default=True``), and ``"any"`` lists both. A deployment may publish
        no platform images, or no default: then create from an image you
        register with :meth:`pull` or :meth:`build`.
        """
        params = page_params(cursor, limit)
        if not isinstance(anonymous, bool):
            raise create_error("anonymous must be a boolean", 400, "BAD_REQUEST", "SDK")
        params["anonymous"] = anonymous
        if platform is not None:
            # The contract's values only: SDK inputs are closed.
            if platform not in ("true", "false", "any"):
                raise create_error('platform must be "true", "false" or "any"', 400, "BAD_REQUEST", "SDK")
            params["platform"] = platform
        if optional_query_text(sandbox_id, "sandbox_id") is not None:
            params["sandbox_id"] = sandbox_id
        if optional_query_text(name, "name") is not None:
            params["name"] = name
        response = await _search_or_list(
            self._transport,
            RequestSpec("GET", "/images/search", params=params),
            RequestSpec("GET", "/images", params=params),
            self._search_probe,
        )
        return expect_images_page(response)

    async def iter(
        self,
        *,
        anonymous: bool = False,
        sandbox_id: Optional[str] = None,
        name: Optional[str] = None,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
        platform: Optional[Literal["true", "false", "any"]] = None,
    ) -> AsyncIterator[Image]:
        async for item in iter_pages(
            lambda next_cursor: self.list(
                anonymous=anonymous,
                sandbox_id=sandbox_id,
                name=name,
                cursor=next_cursor,
                limit=limit,
                platform=platform,
            ),
            cursor,
        ):
            yield item

    async def list_builds(
        self, image: str, /, *, cursor: Optional[str] = None, limit: Optional[int] = None
    ) -> ListResult[ImageBuild]:
        """One page of an image's builds, by the image's ID or name, newest first.

        Each build is one run of the image's Dockerfile on a dedicated builder.
        An image that was not built from a Dockerfile has no builds. An image
        that does not exist raises :class:`NotFoundError`.
        """
        path = f"/images/{_path(image, 'image')}/builds"
        params = page_params(cursor, limit)
        return expect_image_builds_page(await self._transport.send(RequestSpec("GET", path, params=params)))

    async def iter_builds(
        self, image: str, /, *, cursor: Optional[str] = None, limit: Optional[int] = None
    ) -> AsyncIterator[ImageBuild]:
        """Every build of an image, newest first, reading page by page."""
        async for item in iter_pages(
            lambda next_cursor: self.list_builds(image, cursor=next_cursor, limit=limit),
            cursor,
        ):
            yield item


class _SearchProbe:
    """Remembers, for one client and one kind (sandboxes, images, snapshots),
    that the deployment does not serve search, so later pages and calls go
    straight to the list route instead of sending a search request that fails
    first. Same as TypeScript's ``SearchProbe`` and the CLI's ``searchProbe``.
    """

    __slots__ = ("not_served",)

    def __init__(self) -> None:
        self.not_served = False


async def _search_or_list(
    transport: AsyncTransport,
    search: RequestSpec,
    fallback: RequestSpec,
    probe: _SearchProbe,
    page_field: Optional[str] = None,
) -> TransportPayload:
    """One page from the ``search`` route, or from ``fallback`` (the plain list
    route, same query) where search is not served.

    A deployment with search serves its lists from the search route (its list
    route answers 410 ``GONE``); one without it answers the search route with
    501 ``SEARCH_NOT_CONFIGURED`` (an older API with 404). Only those two fall
    back, and ``probe`` remembers it: the client's later calls for that kind
    skip the search request. A remembered fallback that answers 410 ``GONE``
    means the deployment has since started serving its lists from search: the
    probe is forgotten and search is tried once, so a long-lived client
    recovers on its first call after the switch. Any other error, a 503
    ``SEARCH_UNAVAILABLE`` included, is raised. Search results are eventually
    consistent. Same as TypeScript's ``searchOrList``.
    """
    remembered = probe.not_served
    if not remembered:
        try:
            response = await transport.send(search)
            if page_field is None or (
                isinstance(response, dict) and isinstance(response.get(page_field), list)
            ):
                return response
            probe.not_served = True
        except DaytonaError as error:
            if not _search_not_served(error):
                raise
            probe.not_served = True
    try:
        return await transport.send(fallback)
    except DaytonaError as error:
        if not (remembered and _list_retired(error)):
            raise
    probe.not_served = False
    return await transport.send(search)


def _refuse_search_name(ref: str, kind: str) -> None:
    """Refuse ``"search"`` as an image or snapshot reference: ``GET /images/search``
    and ``GET /snapshots/search`` are the search routes, so that name cannot be
    read by name (a get of it would reach the search route). Same as TypeScript's
    ``refuseSearchName``.
    """
    if ref == "search":
        raise create_error(
            f"'search' cannot be looked up by name; it is reserved for the search route — use the {kind} ID",
            400,
            "BAD_REQUEST",
            "SDK",
        )


def _list_retired(error: DaytonaError) -> bool:
    """Whether ``error`` from a list route means the deployment serves that list
    from search now (410 ``GONE``)."""
    return error.status_code == 410 and error.code == "GONE"


def _search_not_served(error: DaytonaError) -> bool:
    """Whether ``error`` from a search route means the deployment does not serve search."""
    if error.status_code == 404:
        return True
    return error.status_code == 501 and error.code == "SEARCH_NOT_CONFIGURED"


def _refuse_resource_search_name(ref: str, kind: str) -> None:
    if ref == "search":
        raise create_error(
            f"'search' cannot be used as a {kind} name; it is reserved for the search route",
            400,
            "BAD_REQUEST",
            "SDK",
        )


def _resource_search_params(
    *,
    q: Optional[str],
    name: Optional[str],
    name_prefix: Optional[str],
    created_start_at: Optional[SearchTimestamp],
    created_end_at: Optional[SearchTimestamp],
    updated_start_at: Optional[SearchTimestamp],
    updated_end_at: Optional[SearchTimestamp],
    sort: Optional[str],
    order: Optional[SearchOrder],
    cursor: Optional[str],
    limit: Optional[int],
    sort_choices: Tuple[str, ...],
) -> Dict[str, JsonValue]:
    params: Dict[str, JsonValue] = {}
    for wire_name, value in (("q", q), ("name", name), ("name_prefix", name_prefix)):
        selected = optional_query_text(value, wire_name)
        if selected is not None:
            params[wire_name] = selected
    for wire_name, value in (
        ("created_start_at", created_start_at),
        ("created_end_at", created_end_at),
        ("updated_start_at", updated_start_at),
        ("updated_end_at", updated_end_at),
    ):
        if value is not None:
            params[wire_name] = search_timestamp(value)
    if sort is not None:
        if sort not in sort_choices:
            raise create_error(f"sort must be one of {', '.join(sort_choices)}", 400, "BAD_REQUEST", "SDK")
        params["sort"] = sort
    if order is not None:
        if order not in ("asc", "desc"):
            raise create_error("order must be one of asc, desc", 400, "BAD_REQUEST", "SDK")
        params["order"] = order
    params.update(page_params(cursor, limit))
    return params


_ARTIFACT_LONGPOLL_MAX_MS = 60_000
#: A long poll that answers sooner than this without a settled status is
#: followed by a pause, so a server that does not hold is not polled in a loop.
_ARTIFACT_MIN_POLL_INTERVAL_S = 1.0
_ARTIFACT_SETTLED_STATUSES = frozenset({"ready", "failed", "error"})
# The image statuses that wait for a builder: the build-queue budget applies.
_AWAITING_BUILDER = frozenset({"queued", "pending"})
_ARTIFACT_HOLD_READ_SLACK_S = 5.0

_Artifact = TypeVar("_Artifact")


def _add_create_timeout(body: JsonObject, create_timeout_seconds: object) -> None:
    """Add a build's ``create_timeout_seconds`` to its body, only when passed."""
    if create_timeout_seconds is None:
        return
    if (
        isinstance(create_timeout_seconds, bool)
        or not isinstance(create_timeout_seconds, int)
        or not -1 <= create_timeout_seconds <= MAX_SAFE_INTEGER
    ):
        raise create_error(
            "create_timeout_seconds must be an integer from -1 (the server maximum) to 9007199254740991",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    if create_timeout_seconds == 0:
        raise create_error("create_timeout_seconds must not be 0", 400, "BAD_REQUEST", "SDK")
    body["create_timeout_seconds"] = create_timeout_seconds


async def _get_artifact(
    transport: AsyncTransport,
    path: str,
    wait: Optional[Literal["ready"]],
    timeout: Optional[float],
    parse: Callable[[TransportPayload], _Artifact],
    status_of: Callable[[_Artifact], str],
    *,
    pending_budget: BuildQueueBudget | None = None,
) -> _Artifact:
    """Read an artifact, as one hold or as repeated holds within a wait budget.

    Without a budget (``timeout`` omitted or ``0``) ``wait="ready"`` makes one
    hold of the server's default length and returns what the server reports. A
    positive budget repeats holds of at most 60 s until the artifact settles
    (``ready``, ``failed`` or ``error``), which is returned for the caller to
    check; a budget above the timer maximum repeats them without a deadline.
    Every read is capped at the wait's deadline, as the sandbox waits are, and
    a budget that runs out before the artifact settles raises
    :class:`RequestTimeoutError` (408, ``REQUEST_TIMEOUT``, ``SDK``), as
    ``images.pull()`` and ``sandbox.wait()`` do: never an unsettled observation.
    A hold that fails transiently is retried with back-off within the budget
    (:mod:`._read_retry`); the timeout then carries the last failure as its cause.
    """
    if wait is not None and wait != "ready":
        raise create_error(f'wait must be "ready" or omitted, got {wait!r}', 400, "BAD_REQUEST", "SDK")
    # The timeout is checked with or without ``wait``, as in TypeScript; without
    # ``wait`` a valid one is unused. Above the timer maximum (an integer too
    # large for a float included) the budget maps to 0.0: holds repeat without
    # a deadline.
    budget = None if timeout is None else wait_budget_seconds(timeout)
    if wait is None:
        return parse(await transport.send(RequestSpec("GET", path)))
    if budget is None or (not isinstance(timeout, bool) and timeout == 0):
        return parse(
            await transport.send(RequestSpec("GET", path, params={"wait": wait}, unbounded_read=True))
        )
    deadline = None if budget == 0 else _clock.monotonic() + budget
    pending = pending_budget

    def timed_out() -> DaytonaError:
        if pending is not None and (deadline is None or pending.deadline < deadline):
            return pending.timed_out()
        return create_error("artifact did not become ready before timeout", 408, "REQUEST_TIMEOUT", "SDK")

    retry = ReadRetry(transport)
    while True:
        active_deadline = deadline
        if pending is not None:
            active_deadline = pending.deadline if deadline is None else min(deadline, pending.deadline)
        remaining = None if active_deadline is None else active_deadline - _clock.monotonic()
        if remaining is not None and remaining <= 0:
            raise timed_out() from retry.last_error
        # A long poll is governed by the wait budget, not the request timeout:
        # each hold is the smaller of the remaining budget and the server's
        # 60 s cap, in whole milliseconds, and the read adds network slack —
        # never past the wait's deadline, as the sandbox waits do.
        hold_ms = (
            _ARTIFACT_LONGPOLL_MAX_MS
            if remaining is None
            else max(1, min(_ARTIFACT_LONGPOLL_MAX_MS, math.ceil(remaining * 1000)))
        )
        slack_read = hold_ms / 1000 + _ARTIFACT_HOLD_READ_SLACK_S
        started = _clock.monotonic()
        try:
            artifact = parse(
                await transport.send(
                    RequestSpec(
                        "GET",
                        path,
                        params={"wait": wait, "timeout_ms": hold_ms},
                        timeout=slack_read if remaining is None else min(slack_read, remaining),
                    )
                )
            )
        except DaytonaError as error:
            # Only expiry of this wait's own cap is the wait running out.
            if (
                isinstance(error, ClientTimeoutError)
                and active_deadline is not None
                and remaining is not None
                and (remaining <= slack_read or _clock.monotonic() >= active_deadline)
            ):
                raise timed_out() from error
            if not retry.note(error):
                raise
            # Never sooner than the one-second poll spacing, whatever the back-off.
            await retry.pause(active_deadline, not_before=started + _ARTIFACT_MIN_POLL_INTERVAL_S)
            continue
        retry.succeeded()
        if status_of(artifact) in _ARTIFACT_SETTLED_STATUSES:
            return artifact
        if status_of(artifact) not in _AWAITING_BUILDER:
            pending = None
            active_deadline = deadline
        if active_deadline is not None and _clock.monotonic() >= active_deadline:
            raise timed_out() from retry.last_error
        elapsed = _clock.monotonic() - started
        if elapsed < _ARTIFACT_MIN_POLL_INTERVAL_S:
            pause = _ARTIFACT_MIN_POLL_INTERVAL_S - elapsed
            if active_deadline is not None:
                pause = min(pause, max(0.0, active_deadline - _clock.monotonic()))
            await anyio.sleep(pause)


class AsyncSnapshotsService:
    """Sandbox snapshot namespace."""

    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport
        self._search_probe = _SearchProbe()

    async def list(
        self,
        *,
        name: Optional[str] = None,
        sandbox_id: Optional[str] = None,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
    ) -> ListResult[Snapshot]:
        """List snapshots, one page.

        Reads ``GET /snapshots/search`` (every region, eventually consistent: a
        snapshot you just captured may be missing until the index catches up; :meth:`get`
        reads it at once) and, on a deployment without search,
        ``GET /snapshots``.
        """
        params = page_params(cursor, limit)
        if optional_query_text(name, "name") is not None:
            params["name"] = name
        if optional_query_text(sandbox_id, "sandbox_id") is not None:
            params["sandbox_id"] = sandbox_id
        response = await _search_or_list(
            self._transport,
            RequestSpec("GET", "/snapshots/search", params=params),
            RequestSpec("GET", "/snapshots", params=params),
            self._search_probe,
        )
        page = expect_list_snapshots_resp(response)
        return ListResult(
            items=[parse_snapshot(item) for item in page.snapshots], next_cursor=page.next_cursor
        )

    async def iter(
        self,
        *,
        name: Optional[str] = None,
        sandbox_id: Optional[str] = None,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
    ) -> AsyncIterator[Snapshot]:
        async for item in iter_pages(
            lambda next_cursor: self.list(
                name=name,
                sandbox_id=sandbox_id,
                cursor=next_cursor,
                limit=limit,
            ),
            cursor,
        ):
            yield item

    async def get(
        self,
        snapshot_id: str,
        /,
        *,
        wait: Optional[Literal["ready"]] = None,
        timeout: Optional[float] = None,
    ) -> Snapshot:
        """Fetch a snapshot; ``wait="ready"`` waits as :meth:`AsyncImagesService.get` does.

        ``"search"`` cannot be looked up by name (``GET /snapshots/search`` is
        the search route): it raises :class:`BadRequestError` before any
        request; read such a snapshot by its ID.
        """
        _refuse_search_name(snapshot_id, "snapshot")
        return await _get_artifact(
            self._transport,
            f"/snapshots/{_path(snapshot_id, 'snapshot_id')}",
            wait,
            timeout,
            lambda payload: parse_snapshot(expect_snapshot(payload)),
            lambda snapshot: snapshot.status,
        )

    async def delete(self, snapshot_id: str, /) -> None:
        """Delete a snapshot by id or name.

        While the only sandboxes still referencing the snapshot are being
        deleted, the API refuses with 409 ``SANDBOX_TRANSITION_IN_PROGRESS``,
        which this method retries for up to 30 seconds (honouring its retry
        hint), or, on an API that does not send that code for deletes yet, a
        plain ``CONFLICT``. A plain ``CONFLICT``, which is also the answer
        while a live sandbox still references the snapshot, raises
        :class:`ConflictError` at once; right after deleting a sandbox, retry
        it after a moment.
        """
        await send_with_transition_retry(
            self._transport, RequestSpec("DELETE", f"/snapshots/{_path(snapshot_id, 'snapshot_id')}")
        )


class AsyncVolumesService:
    """Volume management namespace."""

    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport
        self._search_probe = _SearchProbe()

    async def list(
        self,
        *,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
    ) -> ListResult[Volume]:
        """List volumes through search, falling back where search is not served."""
        return await self._list_page(cursor=cursor, limit=limit)

    async def _list_page(
        self,
        *,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
    ) -> ListResult[Volume]:
        params: Dict[str, JsonValue] = page_params(cursor, limit)
        response = await _search_or_list(
            self._transport,
            RequestSpec("GET", "/volumes/search", params=params),
            RequestSpec("GET", "/volumes", params=params),
            self._search_probe,
            "volumes",
        )
        page = expect_list_volumes_resp(response)
        return ListResult(items=[_volume(volume) for volume in page.volumes], next_cursor=page.next_cursor)

    async def search(
        self,
        *,
        q: Optional[str] = None,
        name: Optional[str] = None,
        name_prefix: Optional[str] = None,
        types: Optional[Union[Literal["disk", "bucket"], Sequence[Literal["disk", "bucket"]]]] = None,
        statuses: Optional[Union[VolumeSearchStatus, Sequence[VolumeSearchStatus]]] = None,
        imported: Optional[bool] = None,
        created_start_at: Optional[SearchTimestamp] = None,
        created_end_at: Optional[SearchTimestamp] = None,
        updated_start_at: Optional[SearchTimestamp] = None,
        updated_end_at: Optional[SearchTimestamp] = None,
        last_used_start_at: Optional[SearchTimestamp] = None,
        last_used_end_at: Optional[SearchTimestamp] = None,
        sort: Optional[VolumeSearchSort] = None,
        order: Optional[SearchOrder] = None,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
    ) -> SearchResult[Volume]:
        """Search volumes with server-side filters and cursor pagination."""
        params = _resource_search_params(
            q=q,
            name=name,
            name_prefix=name_prefix,
            created_start_at=created_start_at,
            created_end_at=created_end_at,
            updated_start_at=updated_start_at,
            updated_end_at=updated_end_at,
            sort=sort,
            order=order,
            cursor=cursor,
            limit=limit,
            sort_choices=("created_at", "updated_at", "name", "used_bytes", "last_used_at", "size_gib"),
        )
        if types is not None:
            selected_types = _comma_list("types", types)
            if any(item not in ("disk", "bucket") for item in selected_types.split(",")):
                raise create_error("types entries must be one of disk, bucket", 400, "BAD_REQUEST", "SDK")
            params["type"] = selected_types
        if statuses is not None:
            selected_statuses = _comma_list("statuses", statuses)
            if any(item not in ("ready", "deleting", "error") for item in selected_statuses.split(",")):
                raise create_error(
                    "statuses entries must be one of ready, deleting, error", 400, "BAD_REQUEST", "SDK"
                )
            params["status"] = selected_statuses
        if imported is not None:
            if not isinstance(imported, bool):
                raise create_error("imported must be a boolean", 400, "BAD_REQUEST", "SDK")
            params["imported"] = "true" if imported else "false"
        for wire_name, value in (
            ("last_used_start_at", last_used_start_at),
            ("last_used_end_at", last_used_end_at),
        ):
            if value is not None:
                params[wire_name] = search_timestamp(value)
        response = await self._transport.send(RequestSpec("GET", "/volumes/search", params=params))
        items, next_cursor, total, relation, raw_relation = parse_search_page(
            response, expect_volume, "volumes"
        )
        return SearchResult(
            items=[_volume(expect_volume(item)) for item in items],
            next_cursor=next_cursor,
            total=total,
            total_relation=relation,
            raw_total_relation=raw_relation,
        )

    async def iter(
        self,
        *,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
    ) -> AsyncIterator[Volume]:
        async for item in iter_pages(
            lambda next_cursor: self._list_page(
                cursor=next_cursor,
                limit=limit,
            ),
            cursor,
        ):
            yield item

    async def get(self, name_or_id: str, /, *, create: bool = False, id_only: bool = False) -> Volume:
        """Fetch by id or name; ``id_only`` disables name fallback.

        ``create=True`` creates the volume named ``name_or_id`` when none is
        found. When another caller creates that name first (the create answers
        409 ``CONFLICT``), the volume is read again by name, a few times over
        about a second, and returned; the conflict is raised if it never
        becomes readable. Any other error is raised as it is.
        """
        _refuse_resource_search_name(name_or_id, "volume")
        path = f"/volumes/{_path(name_or_id, 'name_or_id')}"
        # A truthy string must never act as True (it would create a volume).
        for flag, value in (("create", create), ("id_only", id_only)):
            if not isinstance(value, bool):
                raise create_error(f"{flag} must be a boolean", 400, "BAD_REQUEST", "SDK")
        params: Dict[str, JsonValue] = {"id_only": True} if id_only else {}
        try:
            return _volume(expect_volume(await self._transport.send(RequestSpec("GET", path, params=params))))
        except NotFoundError:
            if not create or id_only:
                raise
        try:
            return await self.create(name=name_or_id)
        except ConflictError as conflict:
            # Only the name conflict a racing create causes; any other 409 is raised.
            if conflict.status_code != 409 or conflict.code != "CONFLICT":
                raise
            for delay in _VOLUME_CONFLICT_REREAD_DELAYS:
                await anyio.sleep(delay)
                try:
                    return _volume(expect_volume(await self._transport.send(RequestSpec("GET", path))))
                except NotFoundError:
                    continue
            raise

    async def create(
        self,
        *,
        name: str,
        size_gib: Optional[int] = None,
        type: Optional[Literal["disk", "bucket"]] = None,
        bucket: Optional[BucketOptions] = None,
    ) -> Volume:
        """Create a volume.

        ``type`` omitted lets the server choose the volume's type; ``size_gib``
        (disk volumes only) omitted uses the server default.

        ``bucket`` mounts an existing S3-compatible bucket of yours as a
        bucket volume (``type`` omitted becomes ``"bucket"``); without it, a
        bucket volume uses a platform-managed bucket. Its credentials are two
        project secret names or an IAM role ARN, never both; ``size_gib`` does
        not apply to a bucket volume. Each is checked before any request.
        """
        if not isinstance(name, str) or not name.strip():
            raise create_error("name must be a non-empty string", 400, "BAD_REQUEST", "SDK")
        _refuse_resource_search_name(name, "volume")
        if type is not None and type not in _VOLUME_CREATE_TYPES:
            raise create_error(
                f"type must be one of {', '.join(_VOLUME_CREATE_TYPES)}", 400, "BAD_REQUEST", "SDK"
            )
        bucket_body = _bucket_body(bucket, type) if bucket is not None else None
        if bucket_body is not None:
            type = "bucket"
        if size_gib is not None and type == "bucket":
            raise create_error(
                "size_gib applies to disk volumes only; a bucket volume has no size",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        if size_gib is not None and (
            isinstance(size_gib, bool)
            or not isinstance(size_gib, int)
            or size_gib <= 0
            or size_gib > INT32_MAX
        ):
            # The contract's int32.
            raise create_error(
                f"size_gib must be a positive integer number of GiB up to {INT32_MAX}",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        body: JsonObject = {"name": name}
        if type is not None:
            body["type"] = type
        if size_gib is not None:
            body["size_gib"] = size_gib
        if bucket_body is not None:
            body["bucket"] = bucket_body
        created = _volume(
            expect_volume(await self._transport.send(RequestSpec("POST", "/volumes", json_body=body)))
        )
        if not created.id.strip():
            # A volume without a usable id cannot be mounted or deleted.
            raise create_error("volume response is missing its id", 400, "BAD_REQUEST", "SDK")
        return created

    async def delete(self, name_or_id: str, /, *, id_only: bool = False) -> None:
        """Request deletion by id or name and return once the API accepts it; ``id_only`` disables name lookup."""
        _refuse_resource_search_name(name_or_id, "volume")
        path = f"/volumes/{_path(name_or_id, 'name_or_id')}"
        if not isinstance(id_only, bool):
            raise create_error("id_only must be a boolean", 400, "BAD_REQUEST", "SDK")
        params: Dict[str, JsonValue] = {"id_only": True} if id_only else {}
        await self._transport.send(RequestSpec("DELETE", path, params=params))


def _bucket_body(bucket: object, volume_type: Optional[str]) -> JsonObject:
    """The wire ``bucket`` of a volume create, refusing what the API would."""

    def refuse(message: str) -> DaytonaError:
        return create_error(message, 400, "BAD_REQUEST", "SDK")

    if not isinstance(bucket, BucketOptions):
        raise refuse("bucket must be a BucketOptions")
    if volume_type is not None and volume_type != "bucket":
        raise refuse("bucket options need type bucket")
    if not isinstance(bucket.name, str) or not bucket.name.strip():
        raise refuse("bucket.name must be a non-empty string")
    body: JsonObject = {"name": bucket.name}
    for field in ("endpoint", "region", "prefix"):
        value = getattr(bucket, field)
        if value is not None:
            if not isinstance(value, str):
                raise refuse(f"bucket.{field} must be a string")
            body[field] = value
    if bucket.path_style is not None:
        if not isinstance(bucket.path_style, bool):
            raise refuse("bucket.path_style must be a boolean")
        body["path_style"] = bucket.path_style
    credentials: JsonObject = {}
    for field in ("access_key_secret", "secret_key_secret", "role_arn"):
        value = getattr(bucket, field)
        if value is not None:
            if not isinstance(value, str) or not value.strip():
                raise refuse(f"bucket.{field} must be a non-empty string")
            credentials[field] = value
    if "role_arn" in credentials:
        if len(credentials) > 1:
            raise refuse(
                "bucket.role_arn replaces bucket.access_key_secret and bucket.secret_key_secret; give one or the other"
            )
    elif not credentials:
        raise refuse(
            "bucket needs access_key_secret and secret_key_secret (project secret names), or role_arn"
        )
    elif len(credentials) == 1:
        raise refuse("bucket.access_key_secret and bucket.secret_key_secret are required together")
    body["credentials"] = credentials
    return body


class AsyncReservationsService:
    """Dedicated-Mac reservations, which macOS sandboxes run on.

    A macOS sandbox runs on a Mac the organization has reserved: reserve one
    here, or let a macOS create buy one (``reservation="new"``, or the
    organization's auto-reserve). A reservation lasts 24-hour periods, each
    charged when it starts. Reserving, renewing and turning auto-renew on need
    macOS access enabled for the organization (otherwise ``403``
    ``FEATURE_NOT_ENABLED``, raised as :class:`FeatureNotEnabledError`);
    listing, reading and turning auto-renew off do not.
    """

    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport

    async def create(
        self,
        *,
        region: str,
        model: Optional[str] = None,
        idempotency_key: Optional[str] = None,
        auto_renew: Optional[bool] = None,
        periods: Optional[int] = None,
        auto_renew_when_empty: Optional[bool] = None,
        term_days: Optional[Literal[1, 30]] = None,
    ) -> MacReservation:
        """Reserve a Mac of ``model`` in ``region``.

        ``model``: Mac model slug from GET /mac-models. Omitted uses the region's default model. An unavailable model is never upgraded.
        ``periods`` buys 1 to 30 periods (default 1), up to the region's limit
        in the Mac catalog. ``term_days`` buys one term instead: 1 (24 hours)
        or 30 (30 days), the terms the catalog prices (``MacPrice.term_prices``);
        automatic renewal then adds one term of the same length. Leave
        ``periods`` out with ``term_days``; the API refuses both. With
        ``auto_renew`` on, ``auto_renew_when_empty`` also renews when no
        sandbox is using the Mac (default false).

        The request always carries an ``Idempotency-Key``: ``idempotency_key``
        when given, otherwise a random UUID the SDK generates for this call.
        Pass your own key if you may retry, so a retry after a lost response
        returns the same reservation instead of reserving a second Mac.
        ``auto_renew`` defaults server-side to the organization's auto-reserve
        setting. Raises :class:`ConflictError` with
        ``code == "NO_MAC_AVAILABLE"`` when no Mac of that model is free in the
        region, and :class:`LimitExceededError` (a :class:`RateLimitError`) with
        ``limit == "max_mac_reservations"`` when the organization holds its Mac reservation limit.
        """
        _check_reservation_options(region=region, model=model, auto_renew=auto_renew)
        _check_reservation_periods(periods)
        _check_reservation_bool("auto_renew_when_empty", auto_renew_when_empty)
        _check_reservation_term_days(term_days)
        headers = _idempotency_headers(idempotency_key)
        body: CreateReservationRequest = {"region_id": region}
        if model is not None:
            body["model"] = model
        if auto_renew is not None:
            body["auto_renew"] = auto_renew
        if periods is not None:
            body["periods"] = periods
        if auto_renew_when_empty is not None:
            body["auto_renew_when_empty"] = auto_renew_when_empty
        if term_days is not None:
            body["term_days"] = term_days
        response = await self._transport.send(
            RequestSpec("POST", "/reservations", json_body=json_object_from_mapping(body), headers=headers)
        )
        return _mac_reservation(response)

    async def create_bulk(
        self,
        *,
        region: str,
        count: int,
        min_count: Optional[int] = None,
        model: Optional[str] = None,
        auto_renew: Optional[bool] = None,
        idempotency_key: Optional[str] = None,
        periods: Optional[int] = None,
        auto_renew_when_empty: Optional[bool] = None,
        term_days: Optional[Literal[1, 30]] = None,
    ) -> MacReservationBatch:
        """Reserve count Macs of one model in region in one request.

        min_count (default count) is the fewest to accept: with fewer Macs free or fewer left under the organization's Mac reservation limit, the request reserves as many as are free and fit, or none, failing with LimitExceededError (a RateLimitError) limit == "max_mac_reservations" when fewer than min_count fit under the limit (checked first), or with ConflictError code == "NO_MAC_AVAILABLE" when fewer than min_count are free. The request always carries an Idempotency-Key: idempotency_key when given, otherwise a random key the SDK generates for this call. Pass your own key if you may retry, so a retry after a lost response returns the same reservations instead of reserving more Macs.

        ``periods``, ``term_days`` and ``auto_renew_when_empty`` apply to every
        Mac, as in :meth:`create`.
        """
        _check_reservation_options(
            region=region, model=model, auto_renew=auto_renew, count=count, min_count=min_count
        )
        _check_reservation_periods(periods)
        _check_reservation_bool("auto_renew_when_empty", auto_renew_when_empty)
        _check_reservation_term_days(term_days)
        headers = _idempotency_headers(idempotency_key)
        body: CreateReservationsBulkRequest = {"region_id": region, "count": count}
        if min_count is not None:
            body["min_count"] = min_count
        if model is not None:
            body["model"] = model
        if auto_renew is not None:
            body["auto_renew"] = auto_renew
        if periods is not None:
            body["periods"] = periods
        if auto_renew_when_empty is not None:
            body["auto_renew_when_empty"] = auto_renew_when_empty
        if term_days is not None:
            body["term_days"] = term_days
        response = await self._transport.send(
            RequestSpec(
                "POST", "/reservations/bulk", json_body=json_object_from_mapping(body), headers=headers
            )
        )
        batch = _expect_model_from_dict(
            response,
            MacReservationBatchWire,
            "bulk reservation response",
            MacReservationBatchWire.model_validate,
        )
        return MacReservationBatch(
            requested=batch.requested,
            reserved=batch.reserved,
            reservations=tuple(_reservation_from_wire(item) for item in batch.reservations),
        )

    async def list(
        self, *, cursor: Optional[str] = None, limit: Optional[int] = None
    ) -> ListResult[MacReservation]:
        """One page of the organization's reservations."""
        params: Dict[str, JsonValue] = page_params(cursor, limit)
        response = await self._transport.send(RequestSpec("GET", "/reservations", params=params))
        page = expect_list_reservations_resp(response)
        return ListResult(
            items=[_reservation_from_wire(item) for item in page.reservations], next_cursor=page.next_cursor
        )

    async def iter(
        self, *, cursor: Optional[str] = None, limit: Optional[int] = None
    ) -> AsyncIterator[MacReservation]:
        """Every reservation of the organization, draining page by page."""
        async for item in iter_pages(
            lambda next_cursor: self.list(cursor=next_cursor, limit=limit),
            cursor,
        ):
            yield item

    async def get(self, reservation_id: str, /) -> MacReservation:
        """Fetch one Mac reservation of the organization by its id.

        A reservation that does not exist, or belongs to another organization,
        raises :class:`NotFoundError`.
        """
        return _mac_reservation(
            await self._transport.send(
                RequestSpec("GET", f"/reservations/{_path(reservation_id, 'reservation_id')}")
            )
        )

    async def renew(
        self, reservation_id: str, /, *, idempotency_key: Optional[str] = None, periods: Optional[int] = None
    ) -> MacReservation:
        """Add 1 to 30 paid periods (default 1), up to the region's limit in the Mac catalog.

        The request always carries an Idempotency-Key: idempotency_key when given, otherwise a random key the SDK generates for this call. Retry with the same key and period count to avoid paying twice.
        Raises LimitExceededError (a RateLimitError) with limit == "max_mac_reservations" when the renewal would keep the organization over its Mac reservation limit.
        """
        # The id first, then the options, as TypeScript checks them.
        path = f"/reservations/{_path(reservation_id, 'reservation_id')}/renew"
        _check_reservation_periods(periods)
        headers = _idempotency_headers(idempotency_key)
        body: CreateReservationRenewalRequest = {} if periods is None else {"periods": periods}
        return _mac_reservation(
            await self._transport.send(
                RequestSpec("POST", path, json_body=json_object_from_mapping(body) if body else None, headers=headers)
            )
        )

    async def update(
        self,
        reservation_id: str,
        /,
        *,
        auto_renew: Optional[bool] = None,
        auto_renew_when_empty: Optional[bool] = None,
    ) -> MacReservation:
        """Change one or both renewal settings. Omitted settings stay unchanged.

        Turning it on needs macOS access enabled for the organization;
        turning it off works without it, so an organization can stop a reservation
        renewing. Raises :class:`ConflictError` when the reservation is no longer live.
        """
        # The id first, then the options, as TypeScript checks them.
        path = f"/reservations/{_path(reservation_id, 'reservation_id')}"
        _check_reservation_bool("auto_renew", auto_renew)
        _check_reservation_bool("auto_renew_when_empty", auto_renew_when_empty)
        body: UpdateReservationRequest = {}
        if auto_renew is not None:
            body["auto_renew"] = auto_renew
        if auto_renew_when_empty is not None:
            body["auto_renew_when_empty"] = auto_renew_when_empty
        if not body:
            raise create_error("set auto_renew or auto_renew_when_empty", 400, "BAD_REQUEST", "SDK")
        return _mac_reservation(
            await self._transport.send(
                RequestSpec(
                    "PATCH",
                    path,
                    json_body=json_object_from_mapping(body),
                )
            )
        )


def _check_reservation_options(
    *, region: object, model: object, auto_renew: object, count: object = 1, min_count: object = None
) -> None:
    """Every reservation option is checked before any request, so none is
    silently dropped from the body (as in TypeScript)."""

    def refuse(message: str) -> DaytonaError:
        return create_error(message, 400, "BAD_REQUEST", "SDK")

    # A blank region names no region and a blank model is the region's default
    # model (the contract), so only a non-string is refused.
    if not isinstance(region, str):
        raise refuse("region must be a string")
    if model is not None and not isinstance(model, str):
        raise refuse("model must be a string")
    _check_reservation_bool("auto_renew", auto_renew)
    # Billed: the counts the contract allows only (count 1 to 100, min_count 1 to count).
    if isinstance(count, bool) or not isinstance(count, int) or not 1 <= count <= 100:
        raise refuse("count must be an integer from 1 to 100")
    if min_count is not None and (
        isinstance(min_count, bool) or not isinstance(min_count, int) or not 1 <= min_count <= count
    ):
        raise refuse("min_count must be an integer from 1 to count")


def _check_reservation_bool(name: str, value: object) -> None:
    if value is not None and not isinstance(value, bool):
        raise create_error(f"{name} must be a boolean", 400, "BAD_REQUEST", "SDK")


def _check_reservation_term_days(term_days: object) -> None:
    # The contract's terms (1 or 30 days); the API decides which a model sells
    # and refuses a term_days sent with periods.
    if term_days is not None and (
        not isinstance(term_days, int) or isinstance(term_days, bool) or term_days not in (1, 30)
    ):
        raise create_error("term_days must be 1 or 30", 400, "BAD_REQUEST", "SDK")


def _check_reservation_periods(periods: object) -> None:
    if periods is not None and (not isinstance(periods, int) or isinstance(periods, bool) or not 1 <= periods <= 30):
        raise create_error("periods must be an integer from 1 to 30", 400, "BAD_REQUEST", "SDK")


def _mac_reservation(response: TransportPayload) -> MacReservation:
    value = _expect_model_from_dict(
        response,
        MacReservationWire,
        "reservation response",
        MacReservationWire.model_validate,
    )
    return _reservation_from_wire(value)


def _reservation_from_wire(value: MacReservationWire | MacReservationListItem) -> MacReservation:
    raw_status = enum_str(value.status)
    raw_origin = enum_str(value.origin)
    raw_end_reason = enum_str(value.end_reason) if value.end_reason is not None else None
    return MacReservation(
        id=value.id,
        org_id=value.org_id,
        project_id=value.project_id,
        region=value.region_id,
        status=_mac_reservation_status(raw_status),
        raw_status=raw_status,
        period_n=value.period_n,
        period_seconds=value.period_seconds,
        created_at=value.created_at,
        slots_used=value.slots_used,
        renewal_pending=value.renewal_pending,
        auto_renew=value.auto_renew,
        auto_renew_when_empty=value.auto_renew_when_empty,
        term_days=int32_field(value.term_days, "term_days", "reservation response"),
        origin=_mac_reservation_origin(raw_origin),
        raw_origin=raw_origin,
        resources_used=mac_resources_from_wire(value.resources_used),
        activated_at=value.activated_at,
        capacity=mac_resources_from_wire(value.capacity) if value.capacity is not None else None,
        model=value.model,
        end_reason=_mac_reservation_end_reason(raw_end_reason),
        raw_end_reason=raw_end_reason,
        ended_at=value.ended_at,
        pending_mac_started_at=value.pending_mac_started_at,
        period_end=value.period_end,
        period_started_at=value.period_started_at,
        reissued_at=value.reissued_at,
        renewal_error=value.renewal_error,
        software=_mac_reservation_software(value.software) if value.software is not None else None,
    )


def _mac_reservation_software(value: MacReservationSoftwareWire) -> MacReservationSoftware:
    return MacReservationSoftware(
        features=tuple(_mac_reservation_feature(feature) for feature in value.features),
        raw_features=tuple(enum_str(feature) for feature in value.features),
        version=value.version,
        build_sha=value.build_sha,
        built_at=value.built_at,
    )


def _volume(value: VolumeWire) -> Volume:
    raw_type = enum_str(value.type)
    raw_status = enum_str(value.status)
    return Volume(
        id=value.id,
        name=value.name,
        type=_volume_type(raw_type),
        raw_type=raw_type,
        status=_volume_state(raw_status),
        raw_status=raw_status,
        created_at=value.created_at,
        updated_at=value.updated_at,
        size_gib=value.size_gib,
        error=value.error,
        last_used_at=value.last_used_at,
        # A plain dict owned by this volume (read-only to type checkers), so
        # asdict / deepcopy / pickle / json.dumps work on the model.
        options=json_object_from_mapping(value.options) if value.options is not None else None,
        used_bytes=value.used_bytes,
        used_bytes_at=value.used_bytes_at,
    )


def _volume_state(value: str) -> VolumeState:
    if value in {"ready", "deleting", "deleted", "error"}:
        return value
    return "unknown"


def _volume_type(value: str) -> VolumeType:
    if value == "disk" or value == "bucket":
        return value
    return "unknown"


def _mac_reservation_status(value: str) -> MacReservationStatus:
    if value in {"pending_charge", "pending_mac", "active", "ending", "released", "failed"}:
        return value
    return "unknown"


def _mac_reservation_end_reason(value: str | None) -> MacReservationEndReason | None:
    if value is None:
        return None
    if value in {"expired", "released", "charge_failed", "not_accepted", "reissued", "operator"}:
        return value
    return "unknown"


def _mac_reservation_origin(value: str) -> MacReservationOrigin:
    if value == "explicit" or value == "auto":
        return value
    return "unknown"


def _mac_reservation_feature(value: MacReservationFeatureWire) -> MacReservationFeature:
    raw = enum_str(value)
    if raw in {
        "network_policy",
        "outbound_proxy",
        "outbound_proxy_credentials",
        "outbound_proxy_identity",
        "outbound_proxy_transparent_tcp",
        "passthrough_domains",
        "identity_tokens",
        "identity_fetch",
        "ca_certificates",
        "desktop_resolution",
    }:
        return raw
    return "unknown"


def _idempotency_headers(idempotency_key: Optional[str]) -> Dict[str, str]:
    if idempotency_key is None:
        return {"Idempotency-Key": str(uuid.uuid4())}
    return {"Idempotency-Key": idempotency_key_text(idempotency_key)}


class AsyncMacModelsService:
    """The Mac model registry (``GET /mac-models``).

    Lists the models ``reservations.create(model=...)`` accepts, with each
    model's CPU cores, physical memory, physical SSD capacity and sandbox
    disk room in MiB, maximum sandbox count, and default sandbox size. ``catalog()`` adds free Macs
    and prices.
    """

    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport

    async def list(self) -> Tuple[MacModel, ...]:
        """Every registered Mac model, ordered by ``id``."""
        return tuple(expect_mac_models(await self._transport.send(RequestSpec("GET", "/mac-models"))))

    async def catalog(self, *, region: Optional[str] = None) -> MacCatalog:
        """Free Macs and prices per Mac model (GET /mac-catalog). available is advisory; price is null when pricing is unavailable."""
        # One region string, checked as every query value is.
        selected = optional_query_text(region, "region")
        params: Dict[str, JsonValue] = {} if selected is None else {"region_ids": selected}
        return expect_mac_catalog(
            await self._transport.send(RequestSpec("GET", "/mac-catalog", params=params))
        )


class AsyncSecretsService:
    """Project secret namespace.

    Project-scoped secrets: named key/value pairs stored
    encrypted in the project. Attach one or more to a sandbox at creation via
    the ``secrets`` create parameter (a list of names). Attached secrets are
    available to outbound HTTPS requests to their allowed domains, not plain
    HTTP requests. Their values never enter the sandbox and are never returned
    by the API (write-only).
    """

    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport
        self._search_probe = _SearchProbe()

    async def list(self, *, cursor: Optional[str] = None, limit: Optional[int] = None) -> ListResult[Secret]:
        """List secret metadata through search, falling back where search is not served."""
        params: Dict[str, JsonValue] = page_params(cursor, limit)
        response = await _search_or_list(
            self._transport,
            RequestSpec("GET", "/secrets/search", params=params),
            RequestSpec("GET", "/secrets", params=params),
            self._search_probe,
            "secrets",
        )
        payload = expect_list_secrets_resp(response)
        return ListResult(
            items=[secret_from_wire(item) for item in payload.secrets], next_cursor=payload.next_cursor
        )

    async def iter(
        self, *, cursor: Optional[str] = None, limit: Optional[int] = None
    ) -> AsyncIterator[Secret]:
        async for item in iter_pages(lambda next_cursor: self.list(cursor=next_cursor, limit=limit), cursor):
            yield item

    async def search(
        self,
        *,
        q: Optional[str] = None,
        name: Optional[str] = None,
        name_prefix: Optional[str] = None,
        allowed_domain: Optional[str] = None,
        created_start_at: Optional[SearchTimestamp] = None,
        created_end_at: Optional[SearchTimestamp] = None,
        updated_start_at: Optional[SearchTimestamp] = None,
        updated_end_at: Optional[SearchTimestamp] = None,
        sort: Optional[SecretSearchSort] = None,
        order: Optional[SearchOrder] = None,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
    ) -> SearchResult[Secret]:
        """Search secret metadata (never values) with server-side filters."""
        params = _resource_search_params(
            q=q,
            name=name,
            name_prefix=name_prefix,
            created_start_at=created_start_at,
            created_end_at=created_end_at,
            updated_start_at=updated_start_at,
            updated_end_at=updated_end_at,
            sort=sort,
            order=order,
            cursor=cursor,
            limit=limit,
            sort_choices=("name", "created_at", "updated_at"),
        )
        if allowed_domain is not None:
            params["allowed_domain"] = optional_query_text(allowed_domain, "allowed_domain")
        response = await self._transport.send(RequestSpec("GET", "/secrets/search", params=params))
        items, next_cursor, total, relation, raw_relation = parse_search_page(
            response, expect_secret, "secrets"
        )
        return SearchResult(
            items=[expect_secret(item) for item in items],
            next_cursor=next_cursor,
            total=total,
            total_relation=relation,
            raw_total_relation=raw_relation,
        )

    async def get(self, name: str, /) -> Secret:
        """Fetch one secret's metadata (never its value)."""
        _refuse_resource_search_name(name, "secret")
        return expect_secret(
            await self._transport.send(RequestSpec("GET", f"/secrets/{_path(name, 'name')}"))
        )

    async def set(
        self,
        name: str,
        value: str,
        /,
        *,
        allowed_domains: Sequence[str],
        description: Optional[str] = None,
        if_not_exists: bool = False,
    ) -> Secret:
        """Create or update a write-only secret.

        ``value`` must not be empty. ``allowed_domains``: The hosts where this
        secret's value may be sent (exact or ``*.`` wildcard), or ``["*"]`` for
        any verified host; it must not be empty (a :class:`Secret` read back
        with no allowed domains is sent nowhere, but ``set()`` cannot create
        one). ``"*"`` lets the value reach any HTTPS host, including one a
        compromised sandbox controls. ``description`` omitted
        (or ``None``) keeps the stored description of an existing secret, read
        first with :meth:`get` (one more request, not atomic with the write; an
        error from it other than not-found fails the call; no read with
        ``if_not_exists=True``); ``""`` clears it.
        """
        _refuse_resource_search_name(name, "secret")
        path = f"/secrets/{_path(name, 'name')}"
        if not isinstance(value, str):
            raise create_error("value must be a string", 400, "BAD_REQUEST", "SDK")
        if not value:
            raise create_error("value must not be empty", 400, "BAD_REQUEST", "SDK")
        if description is not None and not isinstance(description, str):
            raise create_error("description must be a string", 400, "BAD_REQUEST", "SDK")
        if not isinstance(if_not_exists, bool):
            raise create_error("if_not_exists must be a boolean", 400, "BAD_REQUEST", "SDK")
        if (
            isinstance(allowed_domains, str)
            or not isinstance(allowed_domains, SequenceABC)
            or not all(isinstance(domain, str) for domain in allowed_domains)
        ):
            raise create_error("allowed_domains must be a list of strings", 400, "BAD_REQUEST", "SDK")
        if not allowed_domains:
            # The API rejects an empty list (`["*"]` is any verified host).
            raise create_error("allowed_domains must not be empty", 400, "BAD_REQUEST", "SDK")
        body: JsonObject = {"value": value, "allowed_domains": list(allowed_domains)}
        if description is None and not if_not_exists:
            # The API replaces the whole secret: keep the stored description.
            try:
                description = (await self.get(name)).description
            except NotFoundError:
                description = None
        if description is not None:
            body["description"] = description
        headers = {"If-None-Match": "*"} if if_not_exists else {}
        return expect_secret(
            await self._transport.send(RequestSpec("PUT", path, json_body=body, headers=headers))
        )

    async def delete(self, name: str, /) -> None:
        """Delete a secret."""
        _refuse_resource_search_name(name, "secret")
        await self._transport.send(RequestSpec("DELETE", f"/secrets/{_path(name, 'name')}"))


class AsyncRegistriesService:
    """Project container-registry credentials, which image pulls and builds
    use to reach private registries.

    Passwords are write-only: the API never returns them, and the SDK keeps no
    copy of one it sends.
    """

    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport

    async def list(
        self, *, cursor: Optional[str] = None, limit: Optional[int] = None
    ) -> ListResult[Registry]:
        """List one page of registry credential metadata (never passwords)."""
        params: Dict[str, JsonValue] = page_params(cursor, limit)
        return expect_registry_page(
            await self._transport.send(RequestSpec("GET", "/registries", params=params))
        )

    async def iter(
        self, *, cursor: Optional[str] = None, limit: Optional[int] = None
    ) -> AsyncIterator[Registry]:
        async for item in iter_pages(lambda next_cursor: self.list(cursor=next_cursor, limit=limit), cursor):
            yield item

    async def get(self, host: str, /) -> Registry:
        """Fetch one registry credential's metadata (never its password).

        Daytona Cloud does not serve this read yet: until it does, it raises
        :class:`NotFoundError` even for a credential that exists; use
        :meth:`list` or :meth:`iter` there.
        """
        return expect_registry(
            await self._transport.send(RequestSpec("GET", f"/registries/{_path(host, 'host')}"))
        )

    async def set(
        self,
        host: str,
        /,
        *,
        username: str,
        kind: SetRegistryKind,
        password: Optional[str] = None,
        description: Optional[str] = None,
    ) -> Registry:
        """Create or replace the credential for ``host`` and return its metadata.

        The API replaces the whole credential, so each call states all of it,
        with one request: ``kind`` is required (``basic`` for a plain username
        and password), and ``description`` omitted (or ``None``) leaves the
        credential without one. ``password`` (write-only, never returned) is
        required for every kind but ``ecr_role``, whose ``username`` is the IAM
        role ARN the platform assumes.
        """
        path = f"/registries/{_path(host, 'host')}"
        if not isinstance(username, str) or not username.strip():
            raise create_error("username must be a non-empty string", 400, "BAD_REQUEST", "SDK")
        if kind not in REGISTRY_SET_KINDS:
            raise create_error(
                f"kind must be one of {', '.join(REGISTRY_SET_KINDS)}", 400, "BAD_REQUEST", "SDK"
            )
        if password is not None and (not isinstance(password, str) or not password):
            raise create_error("password must be a non-empty string", 400, "BAD_REQUEST", "SDK")
        if description is not None and not isinstance(description, str):
            raise create_error("description must be a string", 400, "BAD_REQUEST", "SDK")
        if password is None and kind != "ecr_role":
            raise create_error("password is required unless kind is ecr_role", 400, "BAD_REQUEST", "SDK")
        body: JsonObject = {"username": username, "kind": kind}
        if password is not None:
            body["password"] = password
        if description is not None:
            body["description"] = description
        return expect_registry(await self._transport.send(RequestSpec("PUT", path, json_body=body)))

    async def delete(self, host: str, /) -> None:
        """Delete the credential for ``host``."""
        await self._transport.send(RequestSpec("DELETE", f"/registries/{_path(host, 'host')}"))
