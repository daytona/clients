# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""An "open enum, or any other string" union in the contract is generated as
its string member, bounds kept: the union accepts the same strings."""

from __future__ import annotations

import json
from typing import Any, Dict

import pytest
from _repo import _repo_file
from open_enum_unions import normalize_spec
from pydantic import ValidationError

from daytona.v2._gen.api.models.gpu_type import GpuType
from daytona.v2._gen.api.models.gpu_type_selector import GpuTypeSelector
from daytona.v2._gen.api.models.sandbox import Sandbox

REF_PREFIX = "#/components/schemas/"
OPEN = {"$ref": REF_PREFIX + "Open"}
CLOSED = {"$ref": REF_PREFIX + "Closed"}

_SANDBOX: Dict[str, Any] = {
    "class": "gpu",
    "cores_max": 1,
    "cpu": 1,
    "disk_mib": 1024,
    "id": "sbx",
    "memory_mib": 1024,
    "name": "sbx",
    "port_map": [],
    "region_id": "r",
    "status": "running",
}


def test_normalize_collapses_open_enum_unions_to_their_string_member() -> None:
    string = {"type": "string", "maxLength": 32}
    spec: Dict[str, Any] = {
        "components": {
            "schemas": {
                "Open": {"type": "string", "enum": ["a", "bb"], "x-daytona-open-enum": True},
                "Closed": {"type": "string", "enum": ["a"], "x-daytona-exact-enum": True},
                "A": {
                    "properties": {
                        "one": {"description": "d", "anyOf": [dict(OPEN), {"type": "string"}]},
                        "reversed": {"anyOf": [dict(string), dict(OPEN)]},
                        "many": {
                            "anyOf": [
                                {"type": "array", "items": dict(OPEN), "maxItems": 8},
                                {"type": "array", "items": dict(string), "maxItems": 8},
                            ]
                        },
                        "closed": {"anyOf": [dict(CLOSED), {"type": "string"}]},
                        "patterned": {"anyOf": [dict(OPEN), {"type": "string", "pattern": "^x"}]},
                        "integer": {"anyOf": [dict(OPEN), {"type": "integer"}]},
                        "three": {"anyOf": [dict(OPEN), {"type": "string"}, {"type": "integer"}]},
                        # An enum value the string member refuses: not the same set.
                        "too_short": {"anyOf": [dict(OPEN), {"type": "string", "maxLength": 1}]},
                        "too_long": {"anyOf": [dict(OPEN), {"type": "string", "minLength": 3}]},
                        # Lists of different bounds: the union is looser than either.
                        "uneven": {
                            "anyOf": [
                                {"type": "array", "items": dict(OPEN), "maxItems": 4},
                                {"type": "array", "items": dict(string), "maxItems": 8},
                            ]
                        },
                    }
                },
            }
        }
    }
    assert normalize_spec(spec) == 3
    props = spec["components"]["schemas"]["A"]["properties"]
    assert props["one"] == {"description": "d", "type": "string"}
    assert props["reversed"] == string
    assert props["many"] == {"type": "array", "items": string, "maxItems": 8}
    for kept in ("closed", "patterned", "integer", "three", "too_short", "too_long", "uneven"):
        assert "anyOf" in props[kept], kept
    # The enum itself stays a schema of its own.
    assert spec["components"]["schemas"]["Open"]["enum"] == ["a", "bb"]


@pytest.mark.parametrize("value", ["h100", "gb10", "future-gpu"])
def test_a_sandbox_gpu_type_keeps_any_string(value: str) -> None:
    for sandbox in (
        Sandbox.from_dict({**_SANDBOX, "gpu_type": value}),
        Sandbox.model_validate({**_SANDBOX, "gpu_type": value}),
    ):
        assert sandbox is not None
        assert sandbox.gpu_type == value
        assert type(sandbox.gpu_type) is str
        assert sandbox.to_dict()["gpu_type"] == value


def test_a_sandbox_gpu_type_that_is_not_a_string_is_refused() -> None:
    with pytest.raises(ValidationError):
        Sandbox.from_dict({**_SANDBOX, "gpu_type": 10})


def test_the_gpu_type_enum_keeps_the_contract_values() -> None:
    # The contract's values, in any order: declaration order is not part of
    # this open enum.
    spec = json.loads(_repo_file("contract/api-openapi.json").read_text())
    expected = set(spec["components"]["schemas"]["GpuType"]["enum"])
    assert {member.value for member in GpuType if member.name != "UNKNOWN_DEFAULT_OPEN_API"} == expected


@pytest.mark.parametrize("value", ["gb10", "future-gpu", ["h100", "future-gpu"]])
def test_the_gpu_type_selector_keeps_any_string(value: object) -> None:
    selector = GpuTypeSelector.from_dict(value)
    assert selector.to_dict() == value


@pytest.mark.parametrize("value", ["x" * 33, ["h100", "x" * 33], ["h100"] * 9])
def test_the_gpu_type_selector_keeps_the_contract_bounds(value: object) -> None:
    # Each type name is at most 32 characters, a list at most 8 names.
    with pytest.raises(ValueError):
        GpuTypeSelector.from_dict(value)
