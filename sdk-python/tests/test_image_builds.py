# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Image build history: ``images.list_builds()`` / ``iter_builds()`` and the
``last_build`` of an image. The TypeScript twin is tests/image-builds.test.ts;
Go's is image_builds_test.go."""

from __future__ import annotations

import dataclasses
from datetime import datetime, timezone

import pytest

from daytona.v2 import BadRequestError, ImageBuild, ListResult
from daytona.v2._api_core import expect_image, expect_image_builds_page, expect_images_page
from daytona.v2._bridge import SyncBridge
from daytona.v2._core import RequestSpec
from daytona.v2._sync.services import ImagesService
from daytona.v2.services import AsyncImagesService

pytestmark = pytest.mark.anyio


class _Api:
    request_timeout_seconds = 30.0
    _source = "sdk-python-async"

    def __init__(self, responses: list[object]) -> None:
        self.responses = responses
        self.specs: list[RequestSpec] = []

    async def send(self, spec: RequestSpec) -> object:
        self.specs.append(spec)
        return self.responses.pop(0)

    async def close(self) -> None:
        pass


def _build(**changes: object) -> dict[str, object]:
    return {
        "id": "6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13",
        "image_id": "img_1",
        "status": "failed",
        "cause": "build_command",
        "charge_status": "sent",
        "billable": True,
        "cpu": 2,
        "memory_mib": 4096,
        "region_id": "region-a",
        "started_at": "2026-01-01T00:00:00Z",
        "ended_at": "2026-01-01T00:03:12Z",
        "duration_seconds": 192,
        "error": "RUN make exited with code 2",
        "created_at": "2026-01-01T00:00:00Z",
        "updated_at": "2026-01-01T00:03:12Z",
        **changes,
    }


def _running_build(**changes: object) -> dict[str, object]:
    return _build(
        status="running",
        cause=None,
        error=None,
        ended_at=None,
        billable=None,
        charge_status="pending",
        **changes,
    )


def _image(**changes: object) -> dict[str, object]:
    return {
        "id": "img_1",
        "anonymous": False,
        "class": "linux",
        "created_at": "2026-01-01T00:00:00Z",
        "updated_at": "2026-01-01T00:00:00Z",
        "origin": "dockerfile",
        "region_id": "region-a",
        "retention": "permanent",
        "status": "failed",
        "format_version": 2,
        "format_outdated": False,
        "region_ids": ["region-a"],
        "platform": False,
        "default": False,
        "deprecated": False,
        "cursor": "img_1",
        **changes,
    }


_EXPECTED_FAILED = ImageBuild(
    id="6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13",
    image_id="img_1",
    status="failed",
    raw_status="failed",
    cpu=2.0,
    memory_mib=4096,
    region="region-a",
    started_at=datetime(2026, 1, 1, tzinfo=timezone.utc),
    duration_seconds=192,
    charge_status="sent",
    raw_charge_status="sent",
    created_at=datetime(2026, 1, 1, tzinfo=timezone.utc),
    updated_at=datetime(2026, 1, 1, 0, 3, 12, tzinfo=timezone.utc),
    cause="build_command",
    raw_cause="build_command",
    error="RUN make exited with code 2",
    ended_at=datetime(2026, 1, 1, 0, 3, 12, tzinfo=timezone.utc),
    billable=True,
)


async def test_list_builds_reads_one_page_of_the_image_builds_by_name() -> None:
    api = _Api([{"image_builds": [_running_build(id="b2"), _build()], "next_cursor": "c2"}])

    page = await AsyncImagesService(api).list_builds("my image", cursor="c1", limit=2)  # type: ignore[arg-type]

    assert [(spec.method, spec.path, spec.params) for spec in api.specs] == [
        ("GET", "/images/my%20image/builds", {"cursor": "c1", "limit": 2})
    ]
    assert isinstance(page, ListResult)
    assert page.next_cursor == "c2"
    assert page.items[1] == _EXPECTED_FAILED
    running = page.items[0]
    assert (running.id, running.status, running.charge_status) == ("b2", "running", "pending")
    assert (running.cause, running.raw_cause, running.error, running.ended_at, running.billable) == (
        None,
        None,
        None,
        None,
        None,
    )


async def test_list_builds_of_an_image_without_builds_is_an_empty_last_page() -> None:
    api = _Api([{"image_builds": []}])

    page = await AsyncImagesService(api).list_builds("img_1")  # type: ignore[arg-type]

    assert page.items == ()
    assert page.next_cursor is None
    assert api.specs[0].params == {}


async def test_iter_builds_walks_every_page_in_order() -> None:
    api = _Api(
        [
            {"image_builds": [_build(id="b3"), _build(id="b2")], "next_cursor": "c2"},
            {"image_builds": [_build(id="b1")], "next_cursor": None},
        ]
    )

    ids = [build.id async for build in AsyncImagesService(api).iter_builds("img_1", limit=2)]  # type: ignore[arg-type]

    assert ids == ["b3", "b2", "b1"]
    assert [spec.params for spec in api.specs] == [{"limit": 2}, {"cursor": "c2", "limit": 2}]


def test_the_sync_twin_lists_and_iterates_builds() -> None:
    api = _Api(
        [
            {"image_builds": [_build()], "next_cursor": None},
            {"image_builds": [_build(id="b1")], "next_cursor": None},
        ]
    )
    bridge = SyncBridge()
    try:
        service = ImagesService(AsyncImagesService(api), bridge)  # type: ignore[arg-type]
        assert service.list_builds("img_1").items == (_EXPECTED_FAILED,)
        assert [build.id for build in service.iter_builds("img_1")] == ["b1"]
    finally:
        bridge.close()


@pytest.mark.parametrize(
    ("changes", "expected"),
    [
        (
            {"status": "queued", "cause": "quota", "charge_status": "refunded"},
            ("unknown", "queued", "unknown", "quota", "unknown", "refunded"),
        ),
        (
            {"status": "succeeded", "cause": "platform", "charge_status": "not_billable"},
            ("succeeded", "succeeded", "platform", "platform", "not_billable", "not_billable"),
        ),
    ],
)
async def test_build_vocabularies_are_closed_and_keep_the_wire_value(
    changes: dict[str, object], expected: tuple[str, ...]
) -> None:
    (build,) = expect_image_builds_page({"image_builds": [_build(**changes)]}).items

    assert (
        build.status,
        build.raw_status,
        build.cause,
        build.raw_cause,
        build.charge_status,
        build.raw_charge_status,
    ) == expected


@pytest.mark.parametrize(
    ("payload", "message"),
    [
        ({"next_cursor": None}, "image_builds is required"),
        ({"image_builds": [_build(id=None)]}, "id is required"),
        ({"image_builds": [_build(cpu="2")]}, "cpu"),
        ({"image_builds": [_build(memory_mib=2**31)]}, "memory_mib must be a signed 32-bit integer"),
        ({"image_builds": [_build(memory_mib=-(2**31) - 1)]}, "memory_mib must be a signed 32-bit integer"),
        ({"image_builds": [_build(started_at="yesterday")]}, "started_at"),
        ({"image_builds": [{k: v for k, v in _build().items() if k != "charge_status"}]}, "charge_status"),
    ],
)
async def test_a_malformed_build_page_is_the_malformed_response_error(
    payload: dict[str, object], message: str
) -> None:
    api = _Api([payload])

    with pytest.raises(BadRequestError) as raised:
        await AsyncImagesService(api).list_builds("img_1")  # type: ignore[arg-type]

    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
    assert message in str(raised.value)


@pytest.mark.parametrize(
    ("image", "cursor", "limit", "message"),
    [
        ("", None, None, "image"),
        ("..", None, None, "image"),
        ("img_1", 5, None, "cursor must be a string"),
        ("img_1", None, 0, "limit must be an integer from 1 to 200"),
        ("img_1", None, 201, "limit must be an integer from 1 to 200"),
    ],
)
async def test_list_builds_refuses_bad_input_before_any_request(
    image: str, cursor: object, limit: object, message: str
) -> None:
    api = _Api([])

    with pytest.raises(BadRequestError, match=message):
        await AsyncImagesService(api).list_builds(image, cursor=cursor, limit=limit)  # type: ignore[arg-type]

    assert api.specs == []


def test_an_image_whose_last_build_memory_is_outside_int32_is_the_malformed_response_error() -> None:
    with pytest.raises(BadRequestError, match="memory_mib must be a signed 32-bit integer") as raised:
        expect_image(_image(last_build=_build(memory_mib=2**31)))

    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")


async def test_an_image_reports_its_last_build_in_a_read_and_in_a_list() -> None:
    detail = expect_image(_image(last_build=_build()))
    page = expect_images_page({"images": [_image(last_build=_build())], "next_cursor": None})

    assert detail.last_build == page.items[0].last_build == _EXPECTED_FAILED


@pytest.mark.parametrize("last_build", [None, "absent"])
async def test_an_image_without_builds_has_no_last_build(last_build: object) -> None:
    image = _image() if last_build == "absent" else _image(last_build=last_build)

    assert expect_image(image).last_build is None
    assert expect_images_page({"images": [image]}).items[0].last_build is None


async def test_a_malformed_last_build_is_the_malformed_response_error() -> None:
    with pytest.raises(BadRequestError, match="duration_seconds must be an integer"):
        expect_image(_image(last_build=_build(duration_seconds="long")))


def test_an_image_build_is_an_immutable_model() -> None:
    with pytest.raises(dataclasses.FrozenInstanceError):
        _EXPECTED_FAILED.status = "running"  # type: ignore[misc]
    assert dataclasses.asdict(_EXPECTED_FAILED)["raw_charge_status"] == "sent"
