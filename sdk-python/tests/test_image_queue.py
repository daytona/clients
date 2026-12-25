# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Images that wait for a builder: the ``queued`` status, the build's own
``create_timeout_seconds``, its queue timing, and a build the server gave up
waiting for. The TypeScript twin is
``tests/queue-timeout.test.ts``; Go holds them in ``images_queue_test.go``."""

from __future__ import annotations

import json
from dataclasses import dataclass, field
from datetime import datetime, timezone

import httpx
import pytest
from test_services_contract import _image

from daytona.v2 import BadRequestError, ImageBuilder, ImageBuildTimeoutError
from daytona.v2._core import JsonObject, parse_image, snapshot_state
from daytona.v2._transport import AsyncTransport
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.services import AsyncImagesService
from daytona.v2.types import DaytonaConfig

pytestmark = pytest.mark.anyio


@dataclass
class _BuildApi:
    """Accepts the build with ``accepted``, then answers each held read with
    the next observation (elapsed seconds, status, error)."""

    accepted: str
    observations: list[tuple[float, str, object]]
    now: float = 0
    submissions: list[JsonObject] = field(default_factory=list)
    creates: list[JsonObject] = field(default_factory=list)

    def handle(self, request: httpx.Request) -> httpx.Response:
        if request.method == "POST":
            if request.url.path == "/images":
                self.submissions.append(json.loads(request.content))
                return httpx.Response(202, json={"id": "img", "status": self.accepted})
            self.creates.append(json.loads(request.content))
            return httpx.Response(201, json={"id": "sbx", "status": "running", "wait_cap_seconds": 0})
        if "wait" not in request.url.params:
            return httpx.Response(200, json=_image("img", self.accepted))
        elapsed, status, error = self.observations.pop(0)
        self.now = elapsed
        return httpx.Response(200, json={**_image("img", status), "error": error})


async def _client(api: _BuildApi, monkeypatch: pytest.MonkeyPatch) -> tuple[AsyncDaytona, httpx.AsyncClient]:
    monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: api.now)
    http = httpx.AsyncClient(transport=httpx.MockTransport(api.handle))
    client = AsyncDaytona(DaytonaConfig(api_key="offline"))
    await client._api.close()
    transport = AsyncTransport("https://api.test", "offline", client=http)
    client._api = transport
    client.images._transport = transport
    return client, http


def test_a_queued_image_reads_as_a_pending_snapshot() -> None:
    assert snapshot_state("queued") == "pending"
    assert snapshot_state("pending") == "pending"
    assert snapshot_state("something-new") == "error"


def test_an_image_reports_its_queue_timing() -> None:
    image = parse_image(
        {**_image("img", "building"), "build_started_at": "2026-12-22T08:01:30Z", "queue_wait_seconds": 90}
    )
    assert image.build_started_at == datetime(2026, 12, 22, 8, 1, 30, tzinfo=timezone.utc)
    assert image.queue_wait_seconds == 90

    queued = parse_image({**_image("img", "queued"), "build_started_at": None, "queue_wait_seconds": None})
    assert (queued.status, queued.build_started_at, queued.queue_wait_seconds) == ("queued", None, None)


@pytest.mark.parametrize(
    ("accepted", "observed"), [("queued", "queued"), ("queued", "pending"), ("pending", "queued")]
)
async def test_the_build_queue_budget_covers_a_queued_build(
    monkeypatch: pytest.MonkeyPatch, accepted: str, observed: str
) -> None:
    # Given a build that waits for a builder past the caller's create budget.
    api = _BuildApi(accepted, [(60, observed, None)])
    client, http = await _client(api, monkeypatch)
    async with http, client:
        # When the build-then-create call waits for it.
        with pytest.raises(ImageBuildTimeoutError) as raised:
            await client.create_from_build(
                ImageBuilder.from_dockerfile("FROM alpine"), wait_seconds=0, create_timeout_seconds=60
            )
    # Then the queue budget, not the build budget, ended it, and no sandbox was created.
    assert (
        str(raised.value)
        == "image build did not start within create_timeout_seconds (60 s); no sandbox was created"
    )
    assert raised.value.reason is None
    assert api.creates == []


async def test_a_build_the_server_gave_up_waiting_for_raises_a_build_timeout(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    api = _BuildApi("queued", [(30, "failed", "queue_timed_out")])
    client, http = await _client(api, monkeypatch)
    async with http, client:
        with pytest.raises(ImageBuildTimeoutError) as raised:
            await client.create_from_build(ImageBuilder.from_dockerfile("FROM alpine"), wait_seconds=0)
    assert str(raised.value) == (
        "image build of img timed out waiting for a builder (queue_timed_out); no sandbox was created"
    )
    assert (raised.value.reason, raised.value.image_id, raised.value.status_code) == (
        "queue_timed_out",
        "img",
        408,
    )
    assert api.creates == []


@pytest.mark.parametrize(("value", "sent"), [(None, None), (600, 600), (-1, -1)])
async def test_a_build_sends_its_create_timeout_only_when_passed(value: int | None, sent: int | None) -> None:
    api = _BuildApi("queued", [])
    async with httpx.AsyncClient(transport=httpx.MockTransport(api.handle)) as http:
        images = AsyncImagesService(AsyncTransport("https://api.test", "offline", client=http))
        await images.build(ImageBuilder.from_dockerfile("FROM alpine"), create_timeout_seconds=value)
    if sent is None:
        assert "create_timeout_seconds" not in api.submissions[0]
    else:
        assert api.submissions[0]["create_timeout_seconds"] == sent


@pytest.mark.parametrize(
    ("value", "message"),
    [
        (True, "create_timeout_seconds must be an integer"),
        ("600", "create_timeout_seconds must be an integer"),
        (1.5, "create_timeout_seconds must be an integer"),
        (-2, "create_timeout_seconds must be an integer"),
        (0, "create_timeout_seconds must not be 0"),
    ],
)
async def test_an_invalid_build_create_timeout_is_refused_before_any_request(
    value: object, message: str
) -> None:
    api = _BuildApi("queued", [])
    async with httpx.AsyncClient(transport=httpx.MockTransport(api.handle)) as http:
        images = AsyncImagesService(AsyncTransport("https://api.test", "offline", client=http))
        with pytest.raises(BadRequestError, match=message):
            await images.build(ImageBuilder.from_dockerfile("FROM alpine"), create_timeout_seconds=value)  # type: ignore[arg-type]
    assert api.submissions == []


async def test_a_pull_the_server_gave_up_waiting_for_raises_a_build_timeout(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    api = _BuildApi("queued", [(30, "failed", "queue_timed_out")])
    async with httpx.AsyncClient(transport=httpx.MockTransport(api.handle)) as http:
        monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: api.now)
        images = AsyncImagesService(AsyncTransport("https://api.test", "offline", client=http))
        with pytest.raises(ImageBuildTimeoutError) as raised:
            await images.pull("python:3.12", timeout=600)
    assert raised.value.reason == "queue_timed_out"
    assert str(raised.value) == "image build of img timed out waiting for a builder (queue_timed_out)"


@pytest.mark.parametrize(("value", "sent"), [(None, None), (20, 20), (-1, -1)])
async def test_a_pull_sends_its_create_timeout_only_when_passed(value: int | None, sent: int | None) -> None:
    api = _BuildApi("ready", [])
    async with httpx.AsyncClient(transport=httpx.MockTransport(api.handle)) as http:
        images = AsyncImagesService(AsyncTransport("https://api.test", "offline", client=http))
        await images.pull("python:3.12", wait=False, create_timeout_seconds=value)
    if sent is None:
        assert "create_timeout_seconds" not in api.submissions[0]
    else:
        assert api.submissions[0]["create_timeout_seconds"] == sent


async def test_a_pull_refuses_a_zero_create_timeout_before_any_request() -> None:
    api = _BuildApi("ready", [])
    async with httpx.AsyncClient(transport=httpx.MockTransport(api.handle)) as http:
        images = AsyncImagesService(AsyncTransport("https://api.test", "offline", client=http))
        with pytest.raises(BadRequestError, match="create_timeout_seconds must not be 0"):
            await images.pull("python:3.12", create_timeout_seconds=0)
    assert api.submissions == []
