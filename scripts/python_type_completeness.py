#!/usr/bin/env python3
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
"""Hold the Python SDK's public type completeness to its committed baseline.

Runs `pyright --verifytypes daytona --ignoreexternal` with the pyright on
PATH (the release pinned in sdk-python's `typecheck` dependency group:
`uv sync --locked --group typecheck`) against the installed `daytona`, and
compares the result with sdk-python/type-completeness.json:

- a symbol with a completeness error that the baseline does not list fails
  (a new gap);
- a listed symbol that no longer has one fails as stale, so the list only
  shrinks: rerun with `--update` and commit the baseline;
- a completeness score below the baseline's fails.

`--update` rewrites the baseline from the current run. The check runs for
Python 3.10, the oldest the SDK supports, whatever interpreter runs it.
"""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import TypedDict

BASELINE = Path(__file__).resolve().parent.parent / "sdk-python" / "type-completeness.json"
PYTHON_VERSION = "3.10"


class Baseline(TypedDict):
    pyright: str
    score: float
    gaps: list[str]


def run_pyright() -> tuple[str, float, set[str]]:
    """(pyright version, completeness score, symbols with an error)."""
    pyright = shutil.which("pyright")
    if pyright is None:
        sys.exit("pyright not found on PATH: run `uv sync --locked --group typecheck` in sdk-python")
    env = {**os.environ, "PYTHONNOUSERSITE": "1"}
    # A scratch working directory: pyright resolves imports from it first.
    with tempfile.TemporaryDirectory() as scratch:
        version = subprocess.run(
            [pyright, "--version"], capture_output=True, text=True, check=True, env=env, cwd=scratch
        ).stdout.split()[-1]
        result = subprocess.run(
            [
                pyright,
                "--outputjson",
                "--pythonversion",
                PYTHON_VERSION,
                "--verifytypes",
                "daytona",
                "--ignoreexternal",
            ],
            capture_output=True,
            text=True,
            env=env,
            cwd=scratch,
            check=False,  # exits 1 whenever the score is below 100%
        )
    try:
        report = json.loads(result.stdout)["typeCompleteness"]
    except (ValueError, KeyError):
        sys.exit(f"pyright --verifytypes gave no report:\n{result.stdout}{result.stderr}")
    if not report.get("pyTypedPath"):
        sys.exit("pyright did not find the installed daytona package (with its py.typed)")
    gaps = {
        symbol["name"]
        for symbol in report["symbols"]
        if any(d["severity"] == "error" for d in symbol["diagnostics"])
    }
    return version, float(report["completenessScore"]), gaps


def compare(baseline: Baseline, score: float, gaps: set[str]) -> list[str]:
    """The ratchet's failures, empty when the run is no worse than the baseline."""
    known = set(baseline["gaps"])
    failures = [f"new gap: {name}" for name in sorted(gaps - known)]
    failures += [f"stale (now complete, remove it): {name}" for name in sorted(known - gaps)]
    if round(score, 6) < round(baseline["score"], 6):
        failures.append(f"score {score:.4%} is below the baseline's {baseline['score']:.4%}")
    return failures


def main(argv: list[str]) -> int:
    version, score, gaps = run_pyright()
    if "--update" in argv:
        BASELINE.write_text(
            json.dumps(Baseline(pyright=version, score=round(score, 6), gaps=sorted(gaps)), indent=2) + "\n"
        )
        print(f"wrote {BASELINE.name}: score {score:.2%}, {len(gaps)} known gaps (pyright {version})")
        return 0
    baseline: Baseline = json.loads(BASELINE.read_text())
    failures = compare(baseline, score, gaps)
    print(
        f"type completeness {score:.2%} (baseline {baseline['score']:.2%}), {len(gaps)} gaps, pyright {version}"
    )
    if version != baseline["pyright"]:
        print(f"note: the baseline was written with pyright {baseline['pyright']}")
    if failures:
        print("\n".join(failures))
        print(
            "\nFix the new gaps (annotate the public symbol), or, for stale entries or a"
            " pyright update, rerun `python scripts/python_type_completeness.py --update`"
            " from the sdk-python environment and commit sdk-python/type-completeness.json."
        )
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
