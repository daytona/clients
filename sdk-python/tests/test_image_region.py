# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Image and snapshot regions: read when the API returns them, empty when it
does not, and the builder's region option with its deprecated older name."""

from __future__ import annotations

import contextlib
import inspect
import json
import tempfile
import warnings
from collections.abc import AsyncIterator, Awaitable, Callable
from pathlib import Path
from typing import Any

import anyio
import httpx
import pytest
from _repo import _repo_file
from network_policy_test_server import FakeApi, PlannedResponse
from optional_fields import OPTIONAL_FIELDS, relax

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError, BuilderSandboxOptions, Image, ImageBuilder, Snapshot, services
from daytona.v2._api_core import expect_image
from daytona.v2._bridge import SyncBridge
from daytona.v2._context_upload import BuildContext
from daytona.v2._core import builder_region
from daytona.v2._sync.services import ImagesService
from daytona.v2._transport import AsyncTransport
from daytona.v2.services import AsyncImagesService, AsyncSnapshotsService
from daytona.v2.types import IMAGE_REGION_DEPRECATION

pytestmark = pytest.mark.anyio

IMAGE: dict[str, Any] = {
    "id": "img",
    "name": None,
    "anonymous": True,
    "class": "linux",
    "created_at": "2026-01-01T00:00:00Z",
    "updated_at": "2026-01-01T00:00:00Z",
    "retention": "idle",
    "origin": "registry",
    "status": "ready",
    "format_version": 2,
    "format_outdated": False,
    "platform": False,
    "default": False,
    "deprecated": False,
}
SNAPSHOT: dict[str, Any] = {
    "id": "snap",
    "name": "saved",
    "class": "linux",
    "kind": "full",
    "status": "ready",
    "created_at": "2026-01-01T00:00:00Z",
    "updated_at": "2026-01-01T00:00:00Z",
}
REGIONS = {"region_id": "eu", "region_ids": ["eu", "us"]}


class Api:
    """An API that reuses every build context and records what it is sent."""

    def __init__(self, regions: dict[str, Any] | None = None) -> None:
        self.regions = regions or {}
        self.sent: list[tuple[str, dict[str, Any]]] = []
        self.declared: list[str | None] = []
        self.selectors: list[str] = []

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.selectors += request.headers.get_list("x-daytona-region")
        if request.method == "POST":
            body = json.loads(request.content)
            self.sent.append((request.url.path, body))
            self.declared.append(request.headers.get("X-Daytona-Deprecated"))
            if request.url.path == "/build-contexts":
                region = body.get("builder_sandbox", {}).get("region_id", "default-region")
                upload = {"id": "ctx", "region_id": region, "state": "ready", "parts": []}
                return httpx.Response(200, json=upload)
            return httpx.Response(202, json={"id": "img", "status": "pending"})
        image, snapshot = {**IMAGE, **self.regions}, {**SNAPSHOT, **self.regions}
        answers: dict[str, dict[str, Any]] = {
            "/images/img": image,
            "/images/search": {"images": [{**image, "cursor": "c"}], "total": 1, "total_relation": "eq"},
            "/snapshots/snap": snapshot,
            "/snapshots/search": {
                "snapshots": [{**snapshot, "cursor": "c"}],
                "total": 1,
                "total_relation": "eq",
            },
        }
        return httpx.Response(200, json=answers[request.url.path])

    def transport(self) -> AsyncTransport:
        client = httpx.AsyncClient(transport=httpx.MockTransport(self))
        return AsyncTransport("https://api.test", client=client)


@pytest.mark.parametrize(
    ("regions", "region", "available_in"),
    [(REGIONS, "eu", ("eu", "us")), ({}, "", ()), ({"region_id": None, "region_ids": None}, "", ())],
    ids=["returned", "absent", "null"],
)
async def test_images_and_snapshots_are_read_with_and_without_regions(
    regions: dict[str, Any], region: str, available_in: tuple[str, ...]
) -> None:
    # Given an API that returns the region fields, or no longer does.
    transport = Api(regions).transport()
    images, snapshots = AsyncImagesService(transport), AsyncSnapshotsService(transport)
    # When details and searches are read.
    found: list[Image | Snapshot] = [await images.get("img"), await snapshots.get("snap")]
    found += (await images.list()).items
    found += (await snapshots.list()).items
    # Then each one parses, with the values it was given or empty ones.
    assert [item.id for item in found] == ["img", "snap", "img", "snap"]
    assert {(item.region, item.available_in) for item in found} == {(region, available_in)}


def test_reading_a_region_never_warns() -> None:
    # Given a model whose region properties are deprecated in the documentation.
    fields = {**IMAGE, **REGIONS}
    image = expect_image(fields)
    # When everything that reads a frozen dataclass's fields runs.
    with warnings.catch_warnings():
        warnings.simplefilter("error")
        # Then no warning is raised.
        assert image.region in repr(image)
        assert image == expect_image(fields)


def test_the_generator_relaxes_only_the_region_fields() -> None:
    contract = json.loads(_repo_file("contract/api-openapi.json").read_text())
    schemas = contract["components"]["schemas"]
    before = {name: list(schema.get("required") or []) for name, schema in schemas.items()}
    relax(contract)
    for name, schema in schemas.items():
        removed = [field for field in before[name] if field not in (schema.get("required") or [])]
        assert set(removed) <= set(OPTIONAL_FIELDS.get(name, [])), name
        assert not set(schema.get("required") or []) & set(OPTIONAL_FIELDS.get(name, [])), name
    # A contract without the fields, or without the schemas, needs no rewrite.
    assert relax(contract) == 0
    assert relax({}) == 0


Call = Callable[..., Awaitable[Image]]
CONTEXT = b"archive bytes"


async def pull(images: AsyncImagesService, **options: object) -> Image:
    return await images.pull("alpine", **options)  # type: ignore[arg-type]


async def build(images: AsyncImagesService, **options: object) -> Image:
    return await images.build(ImageBuilder.from_registry("alpine").run_commands("true"), **options)  # type: ignore[arg-type]


async def build_with_files(images: AsyncImagesService, **options: object) -> Image:
    builder = ImageBuilder.from_registry("alpine").add_local_file(__file__, "/test.py")
    return await images.build(builder, **options)  # type: ignore[arg-type]


async def build_from_context(images: AsyncImagesService, **options: object) -> Image:
    return await images.build_from_context(CONTEXT, **options)  # type: ignore[arg-type]


async def build_from_directory(images: AsyncImagesService, **options: object) -> Image:
    with tempfile.TemporaryDirectory() as directory:
        Path(directory, "Dockerfile").write_text("FROM alpine\n")
        return await images.build_from_context(directory, **options)  # type: ignore[arg-type]


calls = pytest.mark.parametrize(
    "call", [pull, build, build_with_files, build_from_context, build_from_directory]
)


USAGE = r'pass builder_sandbox=\{"region": "<region>"\}$'


def assert_regions(api: Api, region: str | None, declared: str) -> None:
    assert [path for path, _ in api.sent][-1] == "/images"
    for path, body in api.sent:
        # An uploaded build names the region its context was uploaded in.
        uploaded = path == "/images" and "context_upload_id" in body
        expected = "default-region" if region is None and uploaded else region
        assert body.get("builder_sandbox") == (None if expected is None else {"region_id": expected})
        assert "region_id" not in body
    # An image's region travels in the body only, never as create's header.
    assert api.selectors == []
    # Only the submission says whether the deprecated option was used.
    assert api.declared == [None] * (len(api.sent) - 1) + [declared]


@calls
async def test_the_builder_option_selects_the_region_without_a_warning(call: Call) -> None:
    api = Api()
    with warnings.catch_warnings():
        warnings.simplefilter("error")
        await call(AsyncImagesService(api.transport()), builder_sandbox={"region": "eu"})
    assert_regions(api, "eu", "none")


@calls
@pytest.mark.parametrize("both", [False, True], ids=["region", "region and an equal builder option"])
async def test_the_deprecated_option_still_works_and_warns_once(call: Call, both: bool) -> None:
    api = Api()
    options = {"builder_sandbox": {"region": "eu"}} if both else {}
    with pytest.warns(FutureWarning) as captured:
        await call(AsyncImagesService(api.transport()), region="eu", **options)  # type: ignore[arg-type]
    assert [str(warning.message) for warning in captured] == [IMAGE_REGION_DEPRECATION]
    assert captured[0].filename == __file__
    assert_regions(api, "eu", "image-region")


@calls
@pytest.mark.parametrize(
    ("region", "builder", "message"),
    [
        ("us", {"region": "eu"}, "name different regions"),
        ("local", {"region": "eu"}, "name different regions"),
        ("us", {"region": ""}, "name different regions"),
        (None, {"region": " eu"}, r"^builder_sandbox\.region must have no leading"),
        (None, {"region": 5}, r"^builder_sandbox\.region must be a string"),
        (None, "eu", "^builder_sandbox must be a dict; " + USAGE),
        (None, [("region", "eu")], "^builder_sandbox must be a dict; " + USAGE),
        (None, {"cpu": 2, "region": "eu"}, "^builder_sandbox contains unknown fields: cpu; " + USAGE),
        (None, {"region_id": "eu"}, r"unknown fields: region_id \(did you mean region\?\); " + USAGE),
    ],
)
async def test_regions_that_disagree_are_refused_before_any_request(
    call: Call, region: str | None, builder: object, message: str
) -> None:
    api = Api()
    with pytest.raises(BadRequestError, match=message):
        await call(AsyncImagesService(api.transport()), region=region, builder_sandbox=builder)
    assert api.sent == []


@calls
@pytest.mark.parametrize(
    "builder", [None, {}, *({"region": region} for region in (None, "", "   ", " local ", " LOCAL "))]
)
async def test_the_default_region_is_not_sent(call: Call, builder: BuilderSandboxOptions | None) -> None:
    api = Api()
    await call(AsyncImagesService(api.transport()), builder_sandbox=builder)
    assert_regions(api, None, "none")


@calls
@pytest.mark.parametrize("region", ["", "   ", " local ", " LOCAL "])
async def test_a_deprecated_default_region_is_not_sent_but_declared(call: Call, region: str) -> None:
    api = Api()
    with pytest.warns(FutureWarning):
        await call(AsyncImagesService(api.transport()), region=region)
    assert_regions(api, None, "image-region")


@pytest.mark.parametrize("call", [build_with_files, build_from_context])
async def test_a_dict_changed_during_the_upload_keeps_its_first_region(
    call: Call, monkeypatch: pytest.MonkeyPatch
) -> None:
    builder: BuilderSandboxOptions = {"region": "eu"}
    prepare = services.prepared_context

    @contextlib.asynccontextmanager
    async def change_then_prepare(source: BuildContext, dockerfile: str) -> AsyncIterator[Any]:
        builder["region"] = "us"
        async with prepare(source, dockerfile) as archive:
            yield archive

    monkeypatch.setattr(services, "prepared_context", change_then_prepare)
    api = Api()
    await call(AsyncImagesService(api.transport()), builder_sandbox=builder)
    assert_regions(api, "eu", "none")


def test_the_deprecation_text_shows_a_value_that_works() -> None:
    shown = IMAGE_REGION_DEPRECATION.rpartition("; use builder_sandbox=")[2].rstrip(".")
    assert builder_region(None, json.loads(shown)) == "<region>"


def test_a_synchronous_call_refuses_the_api_name_of_the_region() -> None:
    client = Daytona(DaytonaConfig(api_key="test"))
    with client, pytest.raises(BadRequestError, match=USAGE):
        client.v2.images.pull("alpine", builder_sandbox={"region_id": "eu"})  # type: ignore[arg-type]


def test_a_synchronous_call_warns_at_the_callers_line() -> None:
    api = Api()
    bridge = SyncBridge()

    async def make_transport() -> AsyncTransport:
        return api.transport()

    transport = bridge.call(make_transport)
    images = ImagesService(AsyncImagesService(transport), bridge)
    try:
        frame = inspect.currentframe()
        assert frame is not None
        line = frame.f_lineno + 2
        with pytest.warns(FutureWarning) as captured:
            images.pull("alpine", region="eu")
        images.pull("alpine", builder_sandbox={"region": "eu"})
    finally:
        bridge.close(transport.close)
    assert [(warning.filename, warning.lineno) for warning in captured] == [(str(Path(__file__)), line)]
    assert [body["builder_sandbox"] for _, body in api.sent] == [{"region_id": "eu"}] * 2
    assert api.declared == ["image-region", "none"]


@pytest.mark.parametrize(
    "builder", [ImageBuilder.from_registry("alpine"), ImageBuilder.from_dockerfile("FROM a")]
)
@pytest.mark.parametrize("sync", [False, True], ids=["async", "generated-sync"])
async def test_create_from_build_passes_its_region_to_the_builder_without_a_warning(
    builder: ImageBuilder, sync: bool, monkeypatch: pytest.MonkeyPatch
) -> None:
    created = {"id": "sbx", "status": "running", "toolbox_proxy_url": "https://proxy.test"}
    answers = [
        PlannedResponse(202, {"id": "img", "status": "ready"}),
        PlannedResponse(200, IMAGE),
        PlannedResponse(201, created),
    ]
    with FakeApi(answers) as api, warnings.catch_warnings():
        warnings.simplefilter("error", FutureWarning)
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        if sync:

            def run() -> None:
                with Daytona(DaytonaConfig(api_key="key")) as root:
                    root.v2.create_from_build(builder, region="eu", wait_seconds=0)

            await anyio.to_thread.run_sync(run)
        else:
            async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
                await root.v2.create_from_build(builder, region="eu", wait_seconds=0)
    build, _, create = api.requests
    assert json.loads(build.body)["builder_sandbox"] == {"region_id": "eu"}
    assert "region_id" not in json.loads(build.body)
    # The caller named a sandbox region, not the deprecated image option.
    assert build.headers["X-Daytona-Deprecated"] == "none"
    assert json.loads(create.body)["image"] == "img"


async def test_an_empty_region_copied_into_a_create_or_a_restore_is_not_sent(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    created = {"id": "sbx", "status": "running", "toolbox_proxy_url": "https://proxy.test"}
    answers = [
        PlannedResponse(200, IMAGE),
        PlannedResponse(200, SNAPSHOT),
        PlannedResponse(201, created),
        PlannedResponse(201, created),
    ]
    with FakeApi(answers) as api:
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            image = await root.v2.images.get("img")
            snapshot = await root.v2.snapshots.get("snap")
            await root.v2.create(image.id, region=image.region, wait_seconds=0)
            await root.v2.create_from_snapshot(snapshot.id, region=snapshot.region, wait_seconds=0)
    for request in api.requests[2:]:
        assert "region_id" not in json.loads(request.body)
        assert "x-daytona-region" not in {name.lower() for name in request.headers}
