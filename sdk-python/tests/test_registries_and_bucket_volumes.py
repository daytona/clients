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
        (
            {"size_gib": 10, "type": "bucket"},
            "size_gib applies to disk volumes only; a bucket volume has no size",
        ),
        (
            {"bucket": BucketOptions(name="b", access_key_secret=" ", secret_key_secret="S")},
            "bucket.access_key_secret must be a non-empty string",
        ),
        (
            {"bucket": BucketOptions(name="b", role_arn="arn", secret_key_secret=" ")},
            "bucket.secret_key_secret must be a non-empty string",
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
    ("kwargs", "sent"),
    [
        ({"kind": "basic", "password": "pw"}, {"username": "octo", "kind": "basic", "password": "pw"}),
        (
            {"kind": "ghcr", "password": "pw", "description": "team"},
            {"username": "octo", "kind": "ghcr", "password": "pw", "description": "team"},
        ),
        ({"kind": "ecr_role"}, {"username": "octo", "kind": "ecr_role"}),
        (
            {"kind": "gcr", "password": "pw", "description": ""},
            {"username": "octo", "kind": "gcr", "password": "pw", "description": ""},
        ),
    ],
    ids=["basic", "with-description", "ecr-role-no-password", "empty-description"],
)
async def test_registries_set_sends_one_put_with_what_the_caller_states(
    kwargs: dict[str, object], sent: dict[str, object]
) -> None:
    # The API replaces the whole credential, and a deployment may not serve
    # GET /registries/{host} yet: set() never reads first, so nothing it did
    # not state is silently reset or kept.
    api = _Api([dict(_REGISTRY)])

    result = await AsyncRegistriesService(api).set("ghcr.io", username="octo", **kwargs)  # type: ignore[arg-type]

    assert [(spec.method, spec.path) for spec in api.specs] == [("PUT", "/registries/ghcr.io")]
    assert api.specs[0].json_body == sent
    assert result.host == "ghcr.io"


_KINDS = "kind must be one of basic, ghcr, gcr, ecr, ecr_role"


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("kwargs", "message"),
    [
        ({"username": "", "kind": "basic", "password": "pw"}, "username must be a non-empty string"),
        ({"username": "u", "kind": None, "password": "pw"}, _KINDS),
        ({"username": "u", "kind": "harbor", "password": "pw"}, _KINDS),
        ({"username": "u", "kind": "basic", "password": ""}, "password must be a non-empty string"),
        ({"username": "u", "kind": "basic", "password": 5}, "password must be a non-empty string"),
        (
            {"username": "u", "kind": "basic", "password": "pw", "description": 5},
            "description must be a string",
        ),
        ({"username": "u", "kind": "ghcr"}, "password is required unless kind is ecr_role"),
    ],
)
async def test_registries_set_refuses_bad_input_before_any_request(
    kwargs: dict[str, object], message: str
) -> None:
    api = _Api([])
    with pytest.raises(BadRequestError) as raised:
        await AsyncRegistriesService(api).set("ghcr.io", **kwargs)  # type: ignore[arg-type]
    assert str(raised.value) == message
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
    assert api.specs == []


def test_registries_service_has_a_sync_twin_on_the_client() -> None:
    from daytona import Daytona, DaytonaConfig

    with Daytona(DaytonaConfig(api_key="key")) as root:
        assert isinstance(root.v2.registries, RegistriesService)
