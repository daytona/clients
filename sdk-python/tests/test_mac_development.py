# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from datetime import datetime, timezone

import httpx
import pytest
import respx
from test_core import _sandbox_detail_payload

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import MacDevelopment
from daytona.v2.errors import BadRequestError


@pytest.mark.parametrize("included", [True, False, None])
def test_mac_catalog_distinguishes_project_access_from_rentals(included: bool | None) -> None:
    region: dict[str, object] = {"id": "region-b", "default_model": "m4", "models": []}
    if included is not None:
        region["included"] = included
    with respx.mock(base_url="http://api.invalid") as router, Daytona(DaytonaConfig(api_key="key")) as root:
        router.get("/mac-catalog").respond(200, json={"regions": [region]})
        assert root.v2.mac_models.catalog().regions[0].included is included


def test_rejects_explicit_null_mac_development() -> None:
    detail = _sandbox_detail_payload("sbx", "running", sandbox_class="macos", persistent=True)
    with respx.mock(base_url="http://api.invalid") as router, Daytona(DaytonaConfig(api_key="key")) as root:
        router.get("/sandboxes/sbx").respond(200, json={**detail, "mac_development": None})
        with pytest.raises(BadRequestError, match="mac_development"):
            root.v2.get("sbx")


def test_mac_development_reports_only_the_current_attempt() -> None:
    detail = _sandbox_detail_payload("sbx", "paused", sandbox_class="macos", persistent=True)
    attempt = {
        "pause_limit_seconds": 900,
        "pause_deadline_at": "2026-12-01T12:15:00Z",
        "runner_build": "build-a",
        "base_digest": "sha256:abcd",
        "boot_step": "future-step",
        "boot_outcome": "future-outcome",
        "future_field": True,
    }
    next_attempt = {"pause_limit_seconds": 900}
    with respx.mock(base_url="http://api.invalid") as router, Daytona(DaytonaConfig(api_key="key")) as root:
        router.get("/sandboxes/sbx").mock(
            side_effect=[
                httpx.Response(200, json={**detail, "mac_development": attempt}),
                httpx.Response(200, json={**detail, "status": "booting", "mac_development": next_attempt}),
            ]
        )
        sandbox = root.v2.get("sbx")
        assert sandbox.mac_development == MacDevelopment(
            pause_limit_seconds=900,
            pause_deadline_at=datetime(2026, 12, 1, 12, 15, tzinfo=timezone.utc),
            runner_build="build-a",
            base_digest="sha256:abcd",
            boot_step="future-step",
            boot_outcome="future-outcome",
        )
        assert sandbox.reservation_id is None
        sandbox.refresh_data()
        assert sandbox.mac_development == MacDevelopment(pause_limit_seconds=900)


@pytest.mark.anyio
async def test_only_a_full_read_clears_omitted_mac_development() -> None:
    detail = _sandbox_detail_payload("sbx", "running", sandbox_class="macos", persistent=True)
    stopped = {**detail, "status": "stopped"}
    with respx.mock(base_url="http://api.invalid") as router:
        router.get("/sandboxes/sbx").mock(
            side_effect=[
                httpx.Response(200, json={**detail, "mac_development": {"pause_limit_seconds": 300}}),
                httpx.Response(200, json=stopped),
            ]
        )
        router.get("/sandboxes/batch-wait").respond(200, json={"sandboxes": [stopped]})
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            sandbox = await root.v2.get("sbx")
            await sandbox.wait(until="stopped", timeout=5)
            assert sandbox.mac_development == MacDevelopment(pause_limit_seconds=300)
            await sandbox.refresh_data()
            assert sandbox.mac_development is None
