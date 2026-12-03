#!/usr/bin/env python3
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
"""Check that the Python SDK and API clients were installed at their dependency floors.

The python-dependency-ranges CI job installs the packages with `uv pip install --resolution
lowest-direct` and runs this afterwards. Every runtime requirement of the packages
below must be installed at the highest `>=` floor that any installed distribution
declares for it: normally our own floor, or a higher one another package requires
(reported, not an error). A higher installed version means the suite did not run
on the floor, and a requirement without a `>=` floor means it has none to test.
"""

from __future__ import annotations

import sys
from importlib.metadata import PackageNotFoundError, distributions, requires, version

from packaging.requirements import Requirement
from packaging.utils import NormalizedName, canonicalize_name
from packaging.version import Version

PACKAGES = (
    "daytona",
    "daytona-api-client",
    "daytona-api-client-async",
    "daytona-toolbox-api-client",
    "daytona-toolbox-api-client-async",
    "daytona-analytics-api-client",
    "daytona-analytics-api-client-async",
)


def applies(req: Requirement, extras: frozenset[str]) -> bool:
    """Whether `req` is active here with the given extras of its owner enabled."""
    if req.marker is None:
        return True
    return any(req.marker.evaluate({"extra": extra}) for extra in {"", *extras})


def floor_of(req: Requirement) -> Version | None:
    lows = [Version(spec.version) for spec in req.specifier if spec.operator == ">="]
    return max(lows) if lows else None


def main() -> int:
    ours = {canonicalize_name(name) for name in PACKAGES}
    # Our runtime requirements, with our own floor for each, and the extras
    # they enable on other distributions (python-socketio[client], ...).
    own: dict[str, Version] = {}
    enabled: dict[str, set[str]] = {}
    failed = False
    for package in PACKAGES:
        try:
            lines = requires(package) or []
        except PackageNotFoundError:
            print(f"{package} is not installed", file=sys.stderr)
            failed = True
            continue
        for line in lines:
            req = Requirement(line)
            if not applies(req, frozenset()):
                continue
            name = canonicalize_name(req.name)
            enabled.setdefault(name, set()).update(req.extras)
            if name in ours:
                continue
            floor = floor_of(req)
            if floor is None:
                print(f"{package}: {line!r} has no >= floor to test", file=sys.stderr)
                failed = True
                continue
            own[name] = max(floor, own.get(name, floor))
    # The distributions our packages pull in (with the extras they enable),
    # so test tools installed next to them cannot lift a floor unnoticed.
    installed = {canonicalize_name(dist.metadata["Name"]): dist for dist in distributions()}
    closure: set[NormalizedName] = set()
    pending: list[NormalizedName] = list(ours)
    while pending:
        current = pending.pop()
        if current in closure or current not in installed:
            continue
        closure.add(current)
        for line in installed[current].requires or []:
            req = Requirement(line)
            if applies(req, frozenset(enabled.get(current, ()))):
                child = canonicalize_name(req.name)
                enabled.setdefault(child, set()).update(req.extras)
                pending.append(child)
    # The highest floor any of those declares for each of our requirements.
    declared: dict[str, tuple[Version, str]] = {name: (floor, "ours") for name, floor in own.items()}
    for requester in sorted(closure):
        dist = installed[requester]
        extras = frozenset(enabled.get(requester, ()))
        for line in dist.requires or []:
            req = Requirement(line)
            name = canonicalize_name(req.name)
            if name not in own or not applies(req, extras):
                continue
            floor = floor_of(req)
            if floor is not None and floor > declared[name][0]:
                declared[name] = (floor, requester)
    for name in sorted(own):
        installed = Version(version(name))
        expected, source = declared[name]
        if installed != expected:
            print(f"{name} {installed}: expected {expected} ({source})", file=sys.stderr)
            failed = True
        elif source != "ours":
            print(f"{name} {installed}: {source}'s floor (ours is {own[name]})")
        else:
            print(f"{name} {installed}: at its floor")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
