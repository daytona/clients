#!/usr/bin/env python3
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
"""Fail unless every runtime requirement of the installed daytona package
(plus its `otel` extra) is installed at its floor.

The python-lowest CI job runs this after `uv pip install --resolution
lowest-direct`: if another requirement lifts a direct dependency above its
declared floor, the suite would quietly test a newer release than the floor.
The one expected lift is pydantic's own, higher typing-extensions floor on
newer Pythons; the installed version must then equal pydantic's floor.
An optional constraints file (the job's `--constraint`) raises floors the
same way for the Pythons its markers select.
"""

from __future__ import annotations

import sys
from importlib.metadata import requires, version
from pathlib import Path

from packaging.requirements import Requirement
from packaging.utils import canonicalize_name
from packaging.version import Version

# Requirements whose floor pydantic may raise on newer Pythons.
LIFTED_BY_PYDANTIC = {"typing-extensions"}


def floors_of(dist: str, extra: str, *, strict: bool) -> dict[str, Version]:
    """The highest `>=` bound per requirement of `dist` that applies here.

    With `strict`, a requirement without one fails (our own manifest);
    otherwise it is skipped (another package's).
    """
    floors: dict[str, Version] = {}
    for line in requires(dist) or []:
        req = Requirement(line)
        if req.marker is not None and not req.marker.evaluate({"extra": extra}):
            continue
        lows = [Version(s.version) for s in req.specifier if s.operator == ">="]
        if not lows and not strict:
            continue
        if not lows:
            raise SystemExit(
                f"{dist}: no >= floor in {line!r}; teach this script the new range shape"
            )
        name = canonicalize_name(req.name)
        floors[name] = max([*lows, floors.get(name, lows[0])])
    return floors


def constraint_floors(path: str) -> dict[str, Version]:
    """`>=` bounds from a constraints file that apply on this Python."""
    floors: dict[str, Version] = {}
    for raw in Path(path).read_text().splitlines():
        line = raw.split("#", 1)[0].strip()
        if not line:
            continue
        req = Requirement(line)
        if req.marker is not None and not req.marker.evaluate():
            continue
        for spec in req.specifier:
            if spec.operator == ">=":
                name = canonicalize_name(req.name)
                floors[name] = max(
                    Version(spec.version), floors.get(name, Version(spec.version))
                )
    return floors


def main() -> int:
    ours = floors_of("daytona", "otel", strict=True)
    for path in sys.argv[1:]:
        for name, floor in constraint_floors(path).items():
            if name in ours:
                ours[name] = max(ours[name], floor)
    pydantic = {
        name: floor
        for name, floor in floors_of("pydantic", "", strict=False).items()
        if name in LIFTED_BY_PYDANTIC
    }
    failed = False
    for name, floor in sorted(ours.items()):
        installed = Version(version(name))
        expected = max(floor, pydantic.get(name, floor))
        if installed != expected:
            print(f"{name} {installed}: expected {expected}", file=sys.stderr)
            failed = True
        elif expected != floor:
            print(
                f"{name} {installed}: pydantic {version('pydantic')}'s floor (ours is {floor})"
            )
        else:
            print(f"{name} {installed}: at its floor")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
