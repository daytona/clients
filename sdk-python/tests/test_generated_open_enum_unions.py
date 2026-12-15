# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""An "open enum, or any other string" union in the contract is generated as
the open enum itself, which already keeps any string it does not list."""

from __future__ import annotations

from typing import Any, Dict

import pytest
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


def test_normalize_collapses_open_enum_unions_only() -> None:
    string = {"type": "string", "maxLength": 32}
    spec: Dict[str, Any] = {
        "components": {
            "schemas": {
                "Open": {"type": "string", "enum": ["a"], "x-daytona-open-enum": True},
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
                    }
                },
            }
        }
    }
    assert normalize_spec(spec) == 3
    props = spec["components"]["schemas"]["A"]["properties"]
    assert props["one"] == {"description": "d", "allOf": [OPEN]}
    assert props["reversed"] == {"allOf": [OPEN]}
    assert props["many"] == {"type": "array", "items": OPEN, "maxItems": 8}
    for kept in ("closed", "patterned", "integer", "three"):
        assert "anyOf" in props[kept], kept


@pytest.mark.parametrize("value", ["h100", "gb10", "future-gpu"])
def test_a_sandbox_gpu_type_keeps_any_string(value: str) -> None:
    for sandbox in (
        Sandbox.from_dict({**_SANDBOX, "gpu_type": value}),
        Sandbox.model_validate({**_SANDBOX, "gpu_type": value}),
    ):
        assert sandbox is not None
        assert isinstance(sandbox.gpu_type, GpuType)
        assert sandbox.gpu_type.value == value
        assert sandbox.to_dict()["gpu_type"] == value


def test_a_sandbox_gpu_type_that_is_not_a_string_is_refused() -> None:
    with pytest.raises(ValidationError):
        Sandbox.from_dict({**_SANDBOX, "gpu_type": 10})


@pytest.mark.parametrize("value", ["gb10", "future-gpu", ["h100", "future-gpu"]])
def test_the_gpu_type_selector_keeps_any_string(value: object) -> None:
    selector = GpuTypeSelector.from_dict(value)
    assert selector.to_dict() == value
