# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

import json
from uuid import uuid4

import httpx
import pytest

from daytona.v2 import ImageCopy
from daytona.v2._transport import AsyncTransport
from daytona.v2.errors import BadRequestError
from daytona.v2.services import AsyncImagesService


@pytest.mark.anyio
async def test_create_copy_and_wait_with_one_organization_credential() -> None:
    key = str(uuid4())

    def respond(request: httpx.Request) -> httpx.Response:
        if request.method == "POST":
            assert request.url.path == "/orgs/org/image-copies"
            assert request.headers["Idempotency-Key"] == key
            assert json.loads(request.content) == {
                "name": "app",
                "source_image_id": "img_src",
                "source_project_id": "stage",
                "destination_project_id": "prod",
                "region_id": "us",
            }
            return httpx.Response(202, json={"id": "img_dst", "status": "pending"})
        assert request.url.path == "/orgs/org/image-copies/img_dst"
        assert dict(request.url.params) == {
            "region_id": "us",
            "destination_project_id": "prod",
            "wait": "ready",
            "timeout_ms": "0",
        }
        return httpx.Response(200, json={"id": "img_dst", "status": "failed", "error": "copy failed"})

    async with httpx.AsyncClient(transport=httpx.MockTransport(respond)) as client:
        images = AsyncImagesService(AsyncTransport("https://api.test", client=client))
        copy = await images.create_copy(
            "img_src",
            organization_id="org",
            source_project_id="stage",
            destination_project_id="prod",
            region_id="us",
            name="app",
            idempotency_key=key,
        )
        assert copy == ImageCopy(id="img_dst", status="pending")
        result = await images.get_copy(
            copy.id,
            organization_id="org",
            destination_project_id="prod",
            region_id="us",
            wait="ready",
            timeout_ms=0,
        )
        assert result == ImageCopy(id="img_dst", status="failed", error="copy failed")
        with pytest.raises(BadRequestError):
            await images.get_copy(
                copy.id, organization_id="org", destination_project_id="prod", region_id="us", timeout_ms=-1
            )
