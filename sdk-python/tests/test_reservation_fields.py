# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from dataclasses import asdict
from datetime import datetime, timezone
from typing import Final, Literal, get_args

import httpx
import pytest
from typing_extensions import assert_never

from daytona.v2._gen.api import MacReservation as WireReservation
from daytona.v2._gen.api import MacReservationFeature as WireFeature
from daytona.v2._gen.api import MacReservationListItem
from daytona.v2._transport import AsyncTransport
from daytona.v2.services import AsyncReservationsService
from daytona.v2.types import MacReservation, MacReservationFeature, MacReservationSoftware

# Full API response fixture, including optional lifecycle and billing fields.
WIRE: Final = {
    "id": "region-a:reservation-1",
    "org_id": "00000000-0000-0000-0000-000000000001",
    "project_id": "00000000-0000-0000-0000-000000000002",
    "region_id": "region-a",
    "status": "released",
    "origin": "auto",
    "auto_renew": False,
    "auto_renew_when_empty": True,
    "slots_used": 2,
    "model": "m4-10c-16g",
    "capacity": {"cores": 10, "memory_mib": 16384, "disk_mib": 235520},
    "resources_used": {"cores": 5, "memory_mib": 8192, "disk_mib": 117760},
    "period_n": 3,
    "period_seconds": 86400,
    "created_at": "2026-10-20T00:00:00Z",
    "pending_mac_started_at": "2026-10-20T00:01:00Z",
    "activated_at": "2026-10-20T00:02:00Z",
    "period_started_at": "2026-10-22T00:02:00Z",
    "period_end": "2026-10-23T00:02:00Z",
    "reissued_at": "2026-10-21T00:00:00Z",
    "ended_at": "2026-10-23T00:02:01Z",
    "end_reason": "expired",
    "renewal_pending": True,
    "renewal_error": "budget held",
    "term_days": 30,
    "software": {
        "version": "2.0.0",
        "build_sha": "0123456789abcdef0123456789abcdef01234567",
        "built_at": "2026-10-19T00:00:00Z",
        "features": [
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
        ],
    },
}

LIST_ROW: Final = {**WIRE, "cursor": "row-cursor"}

_FEATURES: Final = tuple(feature.value for feature in WireFeature if feature.value != "unknown_default_open_api")

Operation = Literal["get", "create", "renew", "update", "list", "create_bulk"]


@pytest.mark.anyio
@pytest.mark.parametrize("operation", ["get", "create", "renew", "update", "list", "create_bulk"])
async def test_every_reservation_field_when_returned_by_service(operation: Operation) -> None:
    # Given: real wire JSON parsed through the SDK's HTTP transport.
    def respond(request: httpx.Request) -> httpx.Response:
        if request.url.path == "/reservations/bulk":
            return httpx.Response(200, json={"requested": 1, "reserved": 1, "reservations": [WIRE]})
        if request.method == "GET" and request.url.path == "/reservations":
            return httpx.Response(200, json={"reservations": [LIST_ROW], "next_cursor": None})
        return httpx.Response(200, json=WIRE)

    expected = {
        **WIRE,
        **{
            field: datetime.fromisoformat(timestamp.replace("Z", "+00:00"))
            for field, timestamp in (
                ("created_at", "2026-10-20T00:00:00Z"),
                ("pending_mac_started_at", "2026-10-20T00:01:00Z"),
                ("activated_at", "2026-10-20T00:02:00Z"),
                ("period_started_at", "2026-10-22T00:02:00Z"),
                ("period_end", "2026-10-23T00:02:00Z"),
                ("reissued_at", "2026-10-21T00:00:00Z"),
                ("ended_at", "2026-10-23T00:02:01Z"),
            )
        },
        "raw_status": "released",
        "raw_origin": "auto",
        "raw_end_reason": "expired",
        "software": {
            "version": "2.0.0",
            "build_sha": "0123456789abcdef0123456789abcdef01234567",
            "built_at": datetime(2026, 10, 19, tzinfo=timezone.utc),
            "features": _FEATURES,
            "raw_features": _FEATURES,
        },
    }
    # The public dataclass names the region `region`; the wire calls it `region_id`.
    expected["region"] = expected.pop("region_id")
    async with httpx.AsyncClient(transport=httpx.MockTransport(respond)) as http:
        service = AsyncReservationsService(AsyncTransport("https://api.test", client=http))
        # When
        match operation:
            case "get":
                result = await service.get("region-a:reservation-1")
            case "create":
                result = await service.create(region="region-a")
            case "renew":
                result = await service.renew("region-a:reservation-1")
            case "update":
                result = await service.update("region-a:reservation-1", auto_renew=False)
            case "list":
                result = (await service.list()).items[0]
            case "create_bulk":
                result = (await service.create_bulk(region="region-a", count=1)).reservations[0]
            case unreachable:
                assert_never(unreachable)
    # The row cursor is pagination metadata, not a public reservation field.
    assert set(WIRE) == set(WireReservation.model_fields) - {"additional_properties"}
    assert set(LIST_ROW) == set(MacReservationListItem.model_fields) - {"additional_properties"}
    actual = asdict(result)
    actual["capacity"] = asdict(result.capacity) if result.capacity is not None else None
    actual["resources_used"] = asdict(result.resources_used)
    assert actual == expected


@pytest.mark.anyio
@pytest.mark.parametrize("omit", [False, True])
async def test_optional_reservation_fields_when_null_or_omitted(omit: bool) -> None:
    # Given
    optional_fields = (
        "activated_at",
        "auto_renew_when_empty",
        "capacity",
        "model",
        "end_reason",
        "ended_at",
        "pending_mac_started_at",
        "period_end",
        "period_started_at",
        "reissued_at",
        "renewal_error",
        "term_days",
        "software",
    )
    payload = {key: value for key, value in WIRE.items() if key not in optional_fields}
    if not omit:
        payload.update(dict.fromkeys(optional_fields))
    payload.update(auto_renew=True, slots_used=0)
    async with httpx.AsyncClient(
        transport=httpx.MockTransport(lambda request: httpx.Response(200, json=payload))
    ) as http:
        service = AsyncReservationsService(AsyncTransport("https://api.test", client=http))
        # When
        result = await service.get("region-a:reservation-1")
    # Then
    values = asdict(result)
    assert {key: values[key] for key in optional_fields} == dict.fromkeys(optional_fields)
    assert (result.raw_end_reason, result.auto_renew, result.slots_used) == (None, True, 0)


@pytest.mark.anyio
async def test_raw_reservation_enums_when_wire_values_are_unknown() -> None:
    # Given
    payload = {**WIRE, "status": "future_status", "origin": "future_origin", "end_reason": "future_reason"}
    async with httpx.AsyncClient(
        transport=httpx.MockTransport(lambda request: httpx.Response(200, json=payload))
    ) as http:
        service = AsyncReservationsService(AsyncTransport("https://api.test", client=http))
        # When
        result = await service.get("region-a:reservation-1")
    # Then
    assert (result.status, result.raw_status) == ("unknown", "future_status")
    assert (result.origin, result.raw_origin) == ("unknown", "future_origin")
    assert (result.end_reason, result.raw_end_reason) == ("unknown", "future_reason")


async def _get_with_software(software: object) -> MacReservation:
    payload = {**WIRE, "software": software}
    async with httpx.AsyncClient(
        transport=httpx.MockTransport(lambda request: httpx.Response(200, json=payload))
    ) as http:
        return await AsyncReservationsService(AsyncTransport("https://api.test", client=http)).get("id")


def test_the_known_mac_features_are_the_contracts() -> None:
    assert set(get_args(MacReservationFeature)) == {*_FEATURES, "unknown"}


@pytest.mark.anyio
async def test_an_unknown_mac_feature_keeps_its_name_and_position() -> None:
    raw = ("future_option", "outbound_proxy_transparent_tcp", "ca_certificates")
    result = await _get_with_software({"features": list(raw)})
    # version, build_sha and built_at are omitted: each reads None.
    assert result.software == MacReservationSoftware(
        features=("unknown", "outbound_proxy_transparent_tcp", "ca_certificates"), raw_features=raw
    )


@pytest.mark.anyio
async def test_mac_software_reads_null_details_and_no_features() -> None:
    result = await _get_with_software({"version": None, "build_sha": None, "built_at": None, "features": []})
    assert result.software == MacReservationSoftware(features=(), raw_features=())


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("software", "field"),
    [
        ([], "software"),
        ({}, "features"),
        ({"features": None}, "features"),
        ({"features": "network_policy"}, "features"),
        ({"features": [1]}, "features"),
        ({"features": [], "version": 2}, "version"),
        ({"features": [], "build_sha": 2}, "build_sha"),
        ({"features": [], "built_at": "2026-10-19"}, "built_at"),
    ],
)
async def test_malformed_mac_software_is_refused_naming_the_field(software: object, field: str) -> None:
    from daytona.v2 import BadRequestError

    with pytest.raises(BadRequestError, match=field) as caught:
        await _get_with_software(software)
    assert (caught.value.status_code, caught.value.code, caught.value.source) == (400, "BAD_REQUEST", "SDK")


_RESERVATION_TIMESTAMPS = (
    "created_at",
    "activated_at",
    "pending_mac_started_at",
    "period_started_at",
    "period_end",
    "reissued_at",
    "ended_at",
)


@pytest.mark.anyio
@pytest.mark.parametrize("stamp", ["nope", "2026-10-20", "2026-10-20T00:00:00"])
@pytest.mark.parametrize("field", _RESERVATION_TIMESTAMPS)
async def test_a_reservation_timestamp_that_is_not_rfc_3339_is_refused(field: str, stamp: str) -> None:
    # The contract's date-time fields are RFC 3339 timestamps; a date, or one
    # without an offset, is refused naming the field (twin in
    # reservation-fields.test.ts).
    from daytona.v2 import BadRequestError

    def respond(request: httpx.Request) -> httpx.Response:
        return httpx.Response(200, json={**WIRE, field: stamp})

    async with httpx.AsyncClient(transport=httpx.MockTransport(respond)) as http:
        service = AsyncReservationsService(AsyncTransport("https://api.test", client=http))
        with pytest.raises(BadRequestError, match=f"has a {field} that is not an RFC 3339 timestamp"):
            await service.get("region-a:reservation-1")


@pytest.mark.anyio
@pytest.mark.parametrize("term_days", [2**31, -(2**31) - 1])
async def test_a_term_days_outside_32_bits_is_refused(term_days: int) -> None:
    from daytona.v2 import BadRequestError

    payload = {**WIRE, "term_days": term_days}
    async with httpx.AsyncClient(
        transport=httpx.MockTransport(lambda request: httpx.Response(200, json=payload))
    ) as http:
        service = AsyncReservationsService(AsyncTransport("https://api.test", client=http))
        with pytest.raises(BadRequestError, match="term_days") as raised:
            await service.get("region-a:reservation-1")
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
