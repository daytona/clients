# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Collapse "an open enum, or any string" unions in a down-converted spec.

gen-contract.sh runs this on the ephemeral OpenAPI 3.0 copy, never on
contract/. The contract spells a value that is one of an open enum's values or
any other string ``anyOf: [{$ref: E}, {type: string}]`` (and a list of them
``anyOf: [{type: array, items: {$ref: E}}, {type: array, items: {type:
string}}]``). The generated Python enum of an open enum already takes any
string (its ``_missing_`` keeps an unlisted value as a pseudo-member carrying
the wire string), so the union adds nothing but an ``anyOf`` wrapper model,
whose parsing errors are plain ``ValueError`` and which a parent model cannot
validate from the wire value. Each such union is rewritten to the enum alone
(``{allOf: [{$ref: E}]}``, or an array of ``E`` keeping the array's bounds),
with the union's own annotations kept. The string member's ``maxLength`` is
not carried over: the SDK leaves those checks to the API.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path
from typing import Dict, List, Optional, Union

Json = Union[None, bool, int, float, str, List["Json"], Dict[str, "Json"]]

REF_PREFIX = "#/components/schemas/"
OPEN_ENUM = "x-daytona-open-enum"
# Keys a plain string member may carry besides its type.
STRING_BOUNDS = frozenset({"type", "maxLength", "minLength", "description"})
ARRAY_BOUNDS = frozenset({"type", "items", "maxItems", "minItems", "description"})


def _open_enum_ref(member: Json, schemas: Dict[str, Json]) -> Optional[str]:
    """The ``$ref`` of ``member`` when it names an open string enum, else None."""
    if not isinstance(member, dict) or set(member) - {"$ref", "description"}:
        return None
    ref = member.get("$ref")
    if not isinstance(ref, str) or not ref.startswith(REF_PREFIX):
        return None
    target = schemas.get(ref[len(REF_PREFIX) :])
    if isinstance(target, dict) and target.get("type") == "string" and target.get(OPEN_ENUM) is True:
        return ref
    return None


def _plain_string(member: Json) -> bool:
    return isinstance(member, dict) and member.get("type") == "string" and set(member) <= STRING_BOUNDS


def _collapsed(members: Json, schemas: Dict[str, Json]) -> Optional[Dict[str, Json]]:
    """The enum-only schema an ``anyOf`` of an open enum and a plain string
    (or arrays of them) stands for, else None."""
    if not isinstance(members, list) or len(members) != 2:
        return None
    for enum_member, string_member in (members, members[::-1]):
        ref = _open_enum_ref(enum_member, schemas)
        if ref is not None and _plain_string(string_member):
            return {"allOf": [{"$ref": ref}]}
        if (
            isinstance(enum_member, dict)
            and isinstance(string_member, dict)
            and enum_member.get("type") == "array"
            and string_member.get("type") == "array"
            and set(enum_member) <= ARRAY_BOUNDS
            and set(string_member) <= ARRAY_BOUNDS
        ):
            ref = _open_enum_ref(enum_member.get("items"), schemas)
            if ref is not None and _plain_string(string_member.get("items")):
                array: Dict[str, Json] = {"type": "array", "items": {"$ref": ref}}
                for bound in ("minItems", "maxItems"):
                    if bound in enum_member:
                        array[bound] = enum_member[bound]
                return array
    return None


def normalize(node: Json, schemas: Dict[str, Json]) -> int:
    """Rewrite ``node`` in place; return the number of unions collapsed."""
    count = 0
    if isinstance(node, dict):
        replacement = _collapsed(node.get("anyOf"), schemas)
        if replacement is not None and not set(replacement) & (set(node) - {"anyOf"}):
            del node["anyOf"]
            node.update(replacement)
            count += 1
        for value in node.values():
            count += normalize(value, schemas)
    elif isinstance(node, list):
        for value in node:
            count += normalize(value, schemas)
    return count


def normalize_spec(spec: Json) -> int:
    """Collapse every such union in an OpenAPI document."""
    components = spec.get("components") if isinstance(spec, dict) else None
    schemas = components.get("schemas") if isinstance(components, dict) else None
    return normalize(spec, schemas if isinstance(schemas, dict) else {})


def main(argv: List[str]) -> int:
    for arg in argv:
        path = Path(arg)
        spec = json.loads(path.read_text())
        normalize_spec(spec)
        path.write_text(json.dumps(spec, indent=2) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
