#!/usr/bin/env python3
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
"""Fail unless every runtime requirement of the installed daytona package
(plus its `otel` extra) is installed at its floor.

The python-lowest CI job runs this after `uv pip install --resolution
lowest-direct`: if another requirement lifts a direct dependency above its
declared floor, the suite would quietly test a newer release than the floor.
A dependency that a newer allowed pydantic itself needs more of on this
Python (typing-extensions on 3.13+) is reported but allowed.
"""

from __future__ import annotations

import sys
from importlib.metadata import requires, version

from packaging.requirements import Requirement
from packaging.version import Version

# Raised by pydantic's own requirements on newer Pythons, not by ours.
LIFTED_BY_PYDANTIC = {"typing-extensions"}


def main() -> int:
    floors: dict[str, Version] = {}
    for line in requires("daytona") or []:
        req = Requirement(line)
        if req.marker is not None and not req.marker.evaluate({"extra": "otel"}):
            continue
        lows = [Version(s.version) for s in req.specifier if s.operator == ">="]
        if lows:
            floors[req.name] = max(lows + [floors.get(req.name, Version("0"))])
    pydantic_needs = {
        Requirement(r).name: Requirement(r)
        for r in requires("pydantic") or []
        if "extra ==" not in r
    }
    failed = False
    for name, floor in sorted(floors.items()):
        installed = Version(version(name))
        if installed == floor:
            print(f"{name} {installed}: at its floor")
        elif (
            name in LIFTED_BY_PYDANTIC
            and name in pydantic_needs
            and floor not in pydantic_needs[name].specifier
        ):
            print(
                f"{name} {installed}: above its floor {floor}, which pydantic {version('pydantic')} requires"
            )
        else:
            print(f"{name} {installed}: above its floor {floor}", file=sys.stderr)
            failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
