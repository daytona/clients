# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Build queue time shares an explicit sandbox create budget."""

from __future__ import annotations

import json
from dataclasses import dataclass, field

import httpx
import pytest
from test_image_builds import _build
from test_services_contract import _image

from daytona.v2 import ImageBuilder, ImageBuildTimeoutError
from daytona.v2._core import JsonObject
from daytona.v2._sync.daytona import Daytona
from daytona.v2._transport import AsyncTransport
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.types import DaytonaConfig


@dataclass
class BuildAPI:
    observations: list[tuple[float, str]]
    run: int | None = 300
    now: float = 0
    creates: list[JsonObject] = field(default_factory=list)
    holds: list[int] = field(default_factory=list)

    def handle(self, request: httpx.Request) -> httpx.Response:
        if request.method == "POST":
            if request.url.path == "/images":
                self.now = 900  # Submission time is outside both wait budgets.
                return httpx.Response(202, json={"id": "img", "status": "pending"})
            self.creates.append(json.loads(request.content))
            return httpx.Response(201, json={"id": "sbx", "status": "running", "wait_cap_seconds": 0})
        if "wait" not in request.url.params:
            return httpx.Response(200, json=_image("img", "pending"))
        self.holds.append(int(request.url.params["timeout_ms"]))
        elapsed, status = self.observations.pop(0)
        self.now = 900 + elapsed
        body = _image("img", status)
        if self.run is not None:
            body["last_build"] = _build(duration_seconds=self.run)
        return httpx.Response(200, json=body)


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("budget", "observations", "run", "expected"),
    [
        (600, [(100, "building"), (400, "ready")], 300, 500),
        (None, [(100, "building"), (400, "ready")], 300, None),
        (-1, [(100, "building"), (400, "ready")], 300, -1),
        (600, [(100, "build_queued"), (200, "building"), (700, "ready")], 500, 400),
        (600, [(100, "ready")], None, 500),
        (600, [(100.25, "ready")], None, 499),
        (600, [(100, "ready")], 200, 600),
        (60, [(10, "building"), (310, "ready")], 300, 50),
        (60, [(10, "build_queued"), (70, "building"), (310, "ready")], 300, 50),
        (60, [(10, "build_queued"), (70, "pending"), (80, "building"), (310, "ready")], 300, 50),
    ],
)
async def test_create_budget_counts_queue_time_when_image_becomes_ready(
    monkeypatch: pytest.MonkeyPatch,
    budget: int | None,
    observations: list[tuple[float, str]],
    run: int | None,
    expected: int | None,
) -> None:
    # Given an accepted image build and a fake monotonic clock at the HTTP boundary.
    api = BuildAPI(observations, run)
    monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: api.now)
    async with (
        httpx.AsyncClient(transport=httpx.MockTransport(api.handle)) as http,
        AsyncDaytona(DaytonaConfig(api_key="offline")) as client,
    ):
        await client._api.close()
        transport = AsyncTransport("https://api.test", "offline", client=http)
        client._api = transport
        client.images._transport = transport
        # When the build-then-create call reaches the sandbox request.
        await client.create_from_build(
            ImageBuilder.from_dockerfile("FROM alpine"),
            wait_seconds=0,
            create_timeout_seconds=budget,
        )
    # Then only queue time is deducted, with whole seconds rounded down.
    assert len(api.creates) == 1
    if expected is None:
        assert "create_timeout_seconds" not in api.creates[0]
    else:
        assert api.creates[0]["create_timeout_seconds"] == expected


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("observations", "run", "build_timeout", "message", "holds"),
    [
        (
            [(60, "pending")],
            0,
            None,
            "image build did not start within create_timeout_seconds (60 s); no sandbox was created",
            [60_000],
        ),
        (
            [(61, "ready")],
            1,
            None,
            "create_timeout_seconds (60 s) ran out while the image build waited to start; no sandbox was created",
            [60_000],
        ),
        (
            [(60, "ready")],
            None,
            None,
            "create_timeout_seconds (60 s) ran out while the image build waited to start; no sandbox was created",
            [60_000],
        ),
        ([(20, "pending")], 0, 20, "image build did not finish before timeout", [20_000]),
        (
            [(60, "pending")],
            0,
            120,
            "image build did not start within create_timeout_seconds (60 s); no sandbox was created",
            [60_000],
        ),
    ],
)
async def test_no_sandbox_is_created_when_a_build_wait_budget_runs_out(
    monkeypatch: pytest.MonkeyPatch,
    observations: list[tuple[float, str]],
    run: int | None,
    build_timeout: float | None,
    message: str,
    holds: list[int],
) -> None:
    # Given a build whose queue or total wait uses up the applicable budget.
    api = BuildAPI(observations, run)
    monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: api.now)
    async with (
        httpx.AsyncClient(transport=httpx.MockTransport(api.handle)) as http,
        AsyncDaytona(DaytonaConfig(api_key="offline")) as client,
    ):
        await client._api.close()
        transport = AsyncTransport("https://api.test", "offline", client=http)
        client._api = transport
        client.images._transport = transport
        # When the build-then-create call waits for the image.
        with pytest.raises(ImageBuildTimeoutError) as raised:
            await client.create_from_build(
                ImageBuilder.from_dockerfile("FROM alpine"),
                wait_seconds=0,
                create_timeout_seconds=60,
                build_timeout=build_timeout,
            )
    # Then the image remains identifiable and no sandbox request was made.
    assert str(raised.value) == message
    assert (raised.value.status_code, raised.value.code, raised.value.source, raised.value.image_id) == (
        408,
        "REQUEST_TIMEOUT",
        "SDK",
        "img",
    )
    assert api.creates == []
    assert api.holds == holds


@pytest.mark.anyio
async def test_registry_import_keeps_create_timeout_after_pending_past_budget(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Given a bare registry import still pending after its sandbox create timeout.
    api = BuildAPI([(100, "pending"), (200, "ready")], run=None)
    monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: api.now)
    async with (
        httpx.AsyncClient(transport=httpx.MockTransport(api.handle)) as http,
        AsyncDaytona(DaytonaConfig(api_key="offline")) as client,
    ):
        await client._api.close()
        transport = AsyncTransport("https://api.test", "offline", client=http)
        client._api = transport
        client.images._transport = transport
        # When pulling and conversion outlast that timeout.
        await client.create_from_build(
            ImageBuilder.from_registry("alpine"), wait_seconds=0, create_timeout_seconds=60
        )
    # Then the import finishes and sandbox capacity still gets the full budget.
    assert len(api.creates) == 1
    assert api.creates[0]["create_timeout_seconds"] == 60


@pytest.mark.parametrize(
    ("builder", "observations", "run", "expected"),
    [
        (ImageBuilder.from_dockerfile("FROM alpine"), [(100, "building"), (400, "ready")], 300, 500),
        (ImageBuilder.from_registry("alpine"), [(700, "pending"), (800, "ready")], None, 600),
    ],
)
def test_generated_sync_create_uses_the_same_build_queue_budget(
    monkeypatch: pytest.MonkeyPatch,
    builder: ImageBuilder,
    observations: list[tuple[float, str]],
    run: int | None,
    expected: int,
) -> None:
    # Given a generated sync client using the same fake HTTP and monotonic clock.
    api = BuildAPI(observations, run)
    monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: api.now)
    with Daytona(DaytonaConfig(api_key="offline")) as client:
        http = httpx.AsyncClient(transport=httpx.MockTransport(api.handle))
        client._bridge.call(client._impl._api.close)
        transport = AsyncTransport("https://api.test", "offline", client=http)
        client._impl._api = transport
        client._impl.images._transport = transport
        try:
            # When the sync build-then-create call waits for the image.
            client.create_from_build(builder, wait_seconds=0, create_timeout_seconds=600)
        finally:
            client._bridge.call(http.aclose)
    # Then its sandbox request carries the same reduced budget.
    assert api.creates[0]["create_timeout_seconds"] == expected
