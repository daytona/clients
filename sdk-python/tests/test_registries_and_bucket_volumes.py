# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Bucket volumes and the registries service, shared with the TypeScript SDK
(tests/registries-and-bucket-volumes.test.ts) and Go (registry_test.go,
volume_bucket_test.go)."""

from __future__ import annotations

import dataclasses
from datetime import datetime, timezone
from typing import Optional

import pytest

from daytona.v2 import (
    BadRequestError,
    BucketOptions,
    ListResult,
    NotFoundError,
    RegistriesService,
    Registry,
)
from daytona.v2._core import RequestSpec
from daytona.v2.services import AsyncRegistriesService, AsyncVolumesService

_TIME = "2026-01-01T00:00:00Z"
_VOLUME = {
    "id": "vol_1",
    "name": "data",
    "type": "bucket",
    "status": "ready",
    "created_at": _TIME,
    "updated_at": _TIME,
    "options": {"bucket": {"name": "corp-data"}},
}
_REGISTRY = {
    "host": "ghcr.io",
    "kind": "ghcr",
    "username": "octo",
    "description": "kept",
    "created_at": _TIME,
    "updated_at": _TIME,
}


class _Api:
    def __init__(self, responses: list[object]) -> None:
        self.responses = responses
        self.specs: list[RequestSpec] = []

    async def send(self, spec: RequestSpec) -> object:
        self.specs.append(spec)
        response = self.responses.pop(0)
        if isinstance(response, Exception):
            raise response
        return response


def _not_found() -> NotFoundError:
    return NotFoundError("not found", status_code=404, code="NOT_FOUND")


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("bucket", "volume_type", "wire"),
    [
        (
            BucketOptions(name="corp-data", access_key_secret="AWS_KEY", secret_key_secret="AWS_SECRET"),
            None,
            {
                "name": "corp-data",
                "credentials": {"access_key_secret": "AWS_KEY", "secret_key_secret": "AWS_SECRET"},
            },
        ),
        (
            BucketOptions(
                name="corp-data",
                endpoint="https://s3.example.com",
                region="eu-west-1",
                prefix="team/",
                path_style=True,
                role_arn="arn:aws:iam::123456789012:role/daytona-bucket",
            ),
            "bucket",
            {
                "name": "corp-data",
                "endpoint": "https://s3.example.com",
                "region": "eu-west-1",
                "prefix": "team/",
                "path_style": True,
                "credentials": {"role_arn": "arn:aws:iam::123456789012:role/daytona-bucket"},
            },
        ),
    ],
    ids=["secret-names-type-inferred", "role-arn-all-fields"],
)
async def test_volume_create_sends_the_bucket_options(
    bucket: BucketOptions, volume_type: Optional[str], wire: dict[str, object]
) -> None:
    api = _Api([dict(_VOLUME)])

    volume = await AsyncVolumesService(api).create(name="data", type=volume_type, bucket=bucket)  # type: ignore[arg-type]

    assert len(api.specs) == 1
    assert (api.specs[0].method, api.specs[0].path) == ("POST", "/volumes")
    assert api.specs[0].json_body == {"name": "data", "type": "bucket", "bucket": wire}
    assert volume.type == "bucket"
    assert volume.options == {"bucket": {"name": "corp-data"}}


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("kwargs", "message"),
    [
        (
            {"bucket": BucketOptions(name="b", role_arn="arn", access_key_secret="A", secret_key_secret="S")},
            "bucket.role_arn replaces bucket.access_key_secret and bucket.secret_key_secret; give one or the other",
        ),
        (
            {"bucket": BucketOptions(name="b", role_arn="arn", secret_key_secret="S")},
            "bucket.role_arn replaces bucket.access_key_secret and bucket.secret_key_secret; give one or the other",
        ),
        (
            {"bucket": BucketOptions(name="b")},
            "bucket needs access_key_secret and secret_key_secret (project secret names), or role_arn",
        ),
        (
            {"bucket": BucketOptions(name="b", access_key_secret="A")},
            "bucket.access_key_secret and bucket.secret_key_secret are required together",
        ),
        ({"bucket": BucketOptions(name="b", role_arn=" ")}, "bucket.role_arn must be a non-empty string"),
        ({"bucket": BucketOptions(name="b", role_arn=5)}, "bucket.role_arn must be a non-empty string"),  # type: ignore[arg-type]
        ({"bucket": BucketOptions(name=" ", role_arn="arn")}, "bucket.name must be a non-empty string"),
        ({"bucket": BucketOptions(name="b", role_arn="arn", region=5)}, "bucket.region must be a string"),  # type: ignore[arg-type]
        (
            {"bucket": BucketOptions(name="b", role_arn="arn", path_style="yes")},  # type: ignore[arg-type]
            "bucket.path_style must be a boolean",
        ),
        ({"bucket": {"name": "b", "role_arn": "arn"}}, "bucket must be a BucketOptions"),
        (
            {"type": "disk", "bucket": BucketOptions(name="b", role_arn="arn")},
            "bucket options need type bucket",
        ),
        (
            {"size_gib": 10, "bucket": BucketOptions(name="b", role_arn="arn")},
            "size_gib applies to disk volumes only; a bucket volume has no size",
        ),
    ],
)
async def test_volume_create_refuses_bad_bucket_options_before_any_request(
    kwargs: dict[str, object], message: str
) -> None:
    api = _Api([])
    with pytest.raises(BadRequestError) as raised:
        await AsyncVolumesService(api).create(name="data", **kwargs)  # type: ignore[arg-type]
    assert str(raised.value) == message
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
    assert api.specs == []


@pytest.mark.anyio
async def test_volume_create_reads_none_as_omitted() -> None:
    api = _Api([dict(_VOLUME), dict(_VOLUME)])
    volumes = AsyncVolumesService(api)  # type: ignore[arg-type]

    await volumes.create(name="data", bucket=None)
    await volumes.create(name="data", bucket=BucketOptions(name="b", role_arn="arn"))

    assert [spec.json_body for spec in api.specs] == [
        {"name": "data"},
        {"name": "data", "type": "bucket", "bucket": {"name": "b", "credentials": {"role_arn": "arn"}}},
    ]


def test_bucket_options_is_frozen_and_keyword_only() -> None:
    with pytest.raises(TypeError):
        BucketOptions("b")  # type: ignore[misc]
    options = BucketOptions(name="b", role_arn="arn")
    with pytest.raises(dataclasses.FrozenInstanceError):
        options.name = "c"  # type: ignore[misc]


@pytest.mark.anyio
async def test_registries_list_get_and_delete() -> None:
    api = _Api(
        [
            {
                "registries": [_REGISTRY, {**_REGISTRY, "host": "registry.example.com", "kind": "harbor"}],
                "next_cursor": "c2",
            },
            {**_REGISTRY, "description": None},
            None,
        ]
    )
    service = AsyncRegistriesService(api)  # type: ignore[arg-type]

    page = await service.list(cursor="c1", limit=10)
    got = await service.get("localhost:5000/x")
    await service.delete("ghcr.io")

    assert isinstance(page, ListResult)
    assert page.next_cursor == "c2"
    first, second = page.items
    assert first == Registry(
        host="ghcr.io",
        kind="ghcr",
        raw_kind="ghcr",
        username="octo",
        created_at=datetime(2026, 1, 1, tzinfo=timezone.utc),
        updated_at=datetime(2026, 1, 1, tzinfo=timezone.utc),
        description="kept",
    )
    assert (second.kind, second.raw_kind) == ("unknown", "harbor")
    assert got.description is None
    assert [(spec.method, spec.path, spec.params) for spec in api.specs] == [
        ("GET", "/registries", {"cursor": "c1", "limit": 10}),
        ("GET", "/registries/localhost%3A5000%2Fx", {}),
        ("DELETE", "/registries/ghcr.io", {}),
    ]
    assert not any(field.name == "password" for field in dataclasses.fields(Registry))


@pytest.mark.anyio
async def test_registries_iter_walks_every_page() -> None:
    api = _Api(
        [{"registries": [_REGISTRY], "next_cursor": "c2"}, {"registries": [{**_REGISTRY, "host": "b"}]}]
    )
    hosts = [item.host async for item in AsyncRegistriesService(api).iter()]  # type: ignore[arg-type]
    assert hosts == ["ghcr.io", "b"]
    assert [spec.params for spec in api.specs] == [{}, {"cursor": "c2"}]


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("stored", "kwargs", "methods", "sent"),
    [
        (
            None,
            {"password": "pw"},
            ["GET", "PUT"],
            {"username": "octo", "password": "pw"},
        ),
        (
            _REGISTRY,
            {"password": "pw"},
            ["GET", "PUT"],
            {"username": "octo", "kind": "ghcr", "password": "pw", "description": "kept"},
        ),
        (
            {**_REGISTRY, "kind": "ecr_role", "description": None},
            {},
            ["GET", "PUT"],
            {"username": "octo", "kind": "ecr_role"},
        ),
        (
            _REGISTRY,
            {"password": "pw", "kind": "basic", "description": ""},
            ["PUT"],
            {"username": "octo", "kind": "basic", "password": "pw", "description": ""},
        ),
        (
            _REGISTRY,
            {"kind": "ecr_role", "description": "role"},
            ["PUT"],
            {"username": "octo", "kind": "ecr_role", "description": "role"},
        ),
        (
            _REGISTRY,
            {"password": "pw", "kind": "gcr"},
            ["GET", "PUT"],
            {"username": "octo", "kind": "gcr", "password": "pw", "description": "kept"},
        ),
    ],
    ids=[
        "new",
        "keep-kind-and-description",
        "ecr-role-rotation",
        "all-given",
        "ecr-role-given",
        "keep-description",
    ],
)
async def test_registries_set_keeps_what_the_caller_did_not_restate(
    stored: Optional[dict[str, object]],
    kwargs: dict[str, object],
    methods: list[str],
    sent: dict[str, object],
) -> None:
    responses: list[object] = []
    if methods[0] == "GET":
        responses.append(_not_found() if stored is None else dict(stored))
    responses.append(dict(_REGISTRY))
    api = _Api(responses)

    result = await AsyncRegistriesService(api).set("ghcr.io", username="octo", **kwargs)  # type: ignore[arg-type]

    assert [spec.method for spec in api.specs] == methods
    assert api.specs[-1].path == "/registries/ghcr.io"
    assert api.specs[-1].json_body == sent
    assert result.host == "ghcr.io"


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("stored", "kwargs", "message", "requests"),
    [
        (None, {"username": ""}, "username must be a non-empty string", 0),
        (
            None,
            {"username": "u", "password": "pw", "kind": "harbor"},
            "kind must be one of basic, ghcr, gcr, ecr, ecr_role",
            0,
        ),
        (None, {"username": "u", "password": ""}, "password must be a non-empty string", 0),
        (None, {"username": "u", "password": 5}, "password must be a non-empty string", 0),
        (None, {"username": "u", "password": "pw", "description": 5}, "description must be a string", 0),
        (None, {"username": "u", "kind": "ghcr"}, "password is required unless kind is ecr_role", 0),
        (None, {"username": "u"}, "password is required unless kind is ecr_role", 1),
        (_REGISTRY, {"username": "u"}, "password is required unless kind is ecr_role", 1),
    ],
)
async def test_registries_set_refuses_bad_input_before_writing(
    stored: Optional[dict[str, object]], kwargs: dict[str, object], message: str, requests: int
) -> None:
    api = _Api([_not_found() if stored is None else dict(stored)])
    with pytest.raises(BadRequestError) as raised:
        await AsyncRegistriesService(api).set("ghcr.io", **kwargs)  # type: ignore[arg-type]
    assert str(raised.value) == message
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
    assert [spec.method for spec in api.specs] == ["GET"] * requests


@pytest.mark.anyio
async def test_registries_set_fails_on_a_read_error_other_than_not_found() -> None:
    from daytona.v2 import ForbiddenError

    api = _Api([ForbiddenError("forbidden", status_code=403, code="FORBIDDEN")])
    with pytest.raises(ForbiddenError):
        await AsyncRegistriesService(api).set("ghcr.io", username="u", password="pw")  # type: ignore[arg-type]
    assert [spec.method for spec in api.specs] == ["GET"]


def test_registries_service_has_a_sync_twin_on_the_client() -> None:
    from daytona import Daytona, DaytonaConfig

    with Daytona(DaytonaConfig(api_key="key")) as root:
        assert isinstance(root.v2.registries, RegistriesService)
