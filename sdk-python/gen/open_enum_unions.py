# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Collapse "an open enum, or any other string" unions in a down-converted spec.

gen-contract.sh runs this on the ephemeral OpenAPI 3.0 copy, never on
contract/. The contract spells a value that is one of an open enum's values or
any other string ``anyOf: [{$ref: E}, {type: string, maxLength: N}]`` (and a
list of them ``anyOf: [{type: array, items: {$ref: E}}, {type: array, items:
{type: string, ...}}]``). openapi-generator turns such a union into an
``anyOf`` wrapper model whose parsing errors are plain ``ValueError`` and which
a parent model cannot validate from the wire value.

When every value of the enum also meets the string member's bounds, the union
accepts exactly the strings its string member accepts, so it is rewritten to
that string member (or that array of strings), its bounds kept, with the
union's own annotations. The enum stays in the spec as its own schema.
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
STRING_KEYS = frozenset({"type", "maxLength", "minLength", "description"})
ARRAY_KEYS = frozenset({"type", "items", "maxItems", "minItems", "description"})
ARRAY_BOUNDS = ("minItems", "maxItems")


def _open_enum(member: Json, schemas: Dict[str, Json]) -> Optional[List[Json]]:
    """The values of the open string enum ``member`` names, else None."""
    if not isinstance(member, dict) or set(member) - {"$ref", "description"}:
        return None
    ref = member.get("$ref")
    if not isinstance(ref, str) or not ref.startswith(REF_PREFIX):
        return None
    target = schemas.get(ref[len(REF_PREFIX) :])
    if not isinstance(target, dict) or target.get("type") != "string" or target.get(OPEN_ENUM) is not True:
        return None
    values = target.get("enum")
    return values if isinstance(values, list) else None


def _string_accepts_all(member: Json, values: List[Json]) -> bool:
    """Whether ``member`` is a plain (bounded) string schema every enum value meets."""
    if not isinstance(member, dict) or member.get("type") != "string" or set(member) - STRING_KEYS:
        return False
    low, high = member.get("minLength", 0), member.get("maxLength")
    for value in values:
        if not isinstance(value, str) or not isinstance(low, int) or len(value) < low:
            return False
        if high is not None and (not isinstance(high, int) or len(value) > high):
            return False
    return True


def _collapsed(members: Json, schemas: Dict[str, Json]) -> Optional[Dict[str, Json]]:
    """The string-only schema an ``anyOf`` of an open enum and a plain string
    (or arrays of them) accepts the same values as, else None."""
    if not isinstance(members, list) or len(members) != 2:
        return None
    for enum_member, string_member in (members, members[::-1]):
        if not isinstance(enum_member, dict) or not isinstance(string_member, dict):
            continue
        values = _open_enum(enum_member, schemas)
        if values is not None and _string_accepts_all(string_member, values):
            return {key: value for key, value in string_member.items() if key != "description"}
        if (
            enum_member.get("type") == "array"
            and string_member.get("type") == "array"
            and not set(enum_member) - ARRAY_KEYS
            and not set(string_member) - ARRAY_KEYS
            # Arrays of either member: the same list bounds, or the union is looser.
            and all(enum_member.get(bound) == string_member.get(bound) for bound in ARRAY_BOUNDS)
        ):
            values = _open_enum(enum_member.get("items"), schemas)
            items = string_member.get("items")
            if values is not None and _string_accepts_all(items, values):
                return {key: value for key, value in string_member.items() if key != "description"}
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
