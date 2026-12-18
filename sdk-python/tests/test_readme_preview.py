# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Execute the README's preview-helper example against HTTP."""

import json
import re
import runpy
from pathlib import Path

import pytest
import respx
from test_core import _sandbox_detail_payload

from daytona import Daytona, DaytonaConfig


def test_readme_preview_example_makes_the_port_public_and_signs_a_private_link(
    capsys: pytest.CaptureFixture[str],
    tmp_path: Path,
) -> None:
    # Given the README block that chooses between a public URL and a signed link.
    readme = (Path(__file__).resolve().parents[1] / "README.md").read_text()
    source = next(
        block
        for block in re.findall(r"```python\n(.*?)```", readme, re.DOTALL)
        if "ports.expose(8080, public=True)" in block
    )
    script = tmp_path / "preview.py"
    script.write_text(source)
    with respx.mock as wire:
        wire.get("http://api.invalid/sandboxes/sbx").respond(
            200, json=_sandbox_detail_payload("sbx", "running")
        )
        expose = wire.put("http://api.invalid/sandboxes/sbx/ports/8080").respond(
            200,
            json={
                "port": 8080,
                "public": True,
                "url": "https://8080-sbx.preview.invalid",
                "created_at": "2026-01-01T00:00:00Z",
            },
        )
        sign = wire.post("http://api.invalid/sandboxes/sbx/ports/8080/signed-preview-urls").respond(
            200,
            json={
                "url": "https://8080-signed.preview.invalid",
                "token": "signed",
                "expires_at": "2026-01-01T01:00:00Z",
            },
        )
        with Daytona(DaytonaConfig(api_key="key")) as d:
            # When running the exact README block against a fetched sandbox.
            runpy.run_path(str(script), init_globals={"sandbox": d.v2.get("sbx")})

    # Then the public URL comes from a public expose, and the signed link is a
    # separate request with the README's lifetime.
    assert json.loads(expose.calls[0].request.content) == {"public": True}
    assert json.loads(sign.calls[0].request.content) == {"expires_in_seconds": 3600}
    assert (
        capsys.readouterr().out == "https://8080-sbx.preview.invalid\nhttps://8080-signed.preview.invalid\n"
    )
