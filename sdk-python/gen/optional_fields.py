# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Make deprecated response fields optional in a down-converted spec.

gen-contract.sh runs this on the ephemeral OpenAPI 3.0 copy, never on
contract/. The contract still requires the region fields of an image and a
snapshot, but the API will stop returning them, and an SDK release has to read
both answers: with the fields and without. The generated models therefore
accept a response that omits them. A schema that no longer lists a field as
required, or no longer has it, needs no rewrite.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path
from typing import Dict, List, Union

Json = Union[None, bool, int, float, str, List["Json"], Dict[str, "Json"]]

# Schema -> response fields read as optional. SnapshotListItem inherits
# Snapshot's through ``allOf``.
OPTIONAL_FIELDS: Dict[str, List[str]] = {
    "Image": ["region_id", "region_ids"],
    "ImageListItem": ["region_id", "region_ids"],
    "Snapshot": ["region_id", "region_ids"],
}


def relax(spec: Json) -> int:
    """Rewrite ``spec`` in place; return the number of fields made optional."""
    components = spec.get("components") if isinstance(spec, dict) else None
    schemas = components.get("schemas") if isinstance(components, dict) else None
    count = 0
    for name, fields in OPTIONAL_FIELDS.items():
        schema = schemas.get(name) if isinstance(schemas, dict) else None
        required = schema.get("required") if isinstance(schema, dict) else None
        if not isinstance(schema, dict) or not isinstance(required, list):
            continue
        kept = [field for field in required if field not in fields]
        count += len(required) - len(kept)
        schema["required"] = kept
    return count


def main(argv: List[str]) -> int:
    for arg in argv:
        path = Path(arg)
        spec = json.loads(path.read_text())
        relax(spec)
        path.write_text(json.dumps(spec, indent=2) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
