# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The public type-completeness ratchet (scripts/python_type_completeness.py,
run by the sdk-ci job with the pinned pyright): its comparison with the
committed baseline, and the baseline's shape."""

from __future__ import annotations

import importlib.util
import json
from types import ModuleType

from _repo import _repo_file


def _ratchet() -> ModuleType:
    path = _repo_file("scripts/python_type_completeness.py")
    spec = importlib.util.spec_from_file_location("python_type_completeness", path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_a_new_gap_a_stale_entry_and_a_lower_score_fail() -> None:
    compare = _ratchet().compare
    baseline = {"pyright": "1", "score": 0.9, "gaps": ["daytona.a", "daytona.b"]}
    assert compare(baseline, 0.9, {"daytona.a", "daytona.b"}) == []
    assert compare(baseline, 0.95, {"daytona.a", "daytona.b"}) == []
    assert compare(baseline, 0.9, {"daytona.a", "daytona.b", "daytona.c"}) == ["new gap: daytona.c"]
    assert compare(baseline, 0.9, {"daytona.a"}) == ["stale (now complete, remove it): daytona.b"]
    assert compare(baseline, 0.89, {"daytona.a", "daytona.b"}) == [
        "score 89.0000% is below the baseline's 90.0000%"
    ]


def test_the_committed_baseline_is_sorted_and_names_the_pinned_pyright() -> None:
    baseline = json.loads(_repo_file("sdk-python/type-completeness.json").read_text())
    assert set(baseline) == {"pyright", "score", "gaps"}
    assert baseline["gaps"] == sorted(set(baseline["gaps"]))
    assert 0 < baseline["score"] <= 1
    pyproject = _repo_file("sdk-python/pyproject.toml").read_text()
    assert f'"pyright[nodejs]=={baseline["pyright"]}"' in pyproject
