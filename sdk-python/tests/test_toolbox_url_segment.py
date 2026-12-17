# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A toolbox URL without a placeholder carries the sandbox id as one
percent-encoded path segment, as the placeholder form and every sandbox route
do."""

import pytest

from daytona.v2.errors import BadRequestError
from daytona.v2.sandbox import _scoped_toolbox_url


@pytest.mark.parametrize(
    ("sandbox_id", "segment"),
    [("a/b", "a%2Fb"), ("a?b", "a%3Fb"), ("a#b", "a%23b"), ("a/../b", "a%2F..%2Fb")],
)
def test_toolbox_url_without_placeholder_carries_the_id_as_one_segment(sandbox_id: str, segment: str) -> None:
    assert (
        _scoped_toolbox_url(sandbox_id, direct=None, base="https://tb.invalid/proxy")
        == f"https://tb.invalid/proxy/{segment}"
    )


@pytest.mark.parametrize("sandbox_id", [".", ".."])
def test_toolbox_url_without_placeholder_refuses_a_dot_id(sandbox_id: str) -> None:
    with pytest.raises(BadRequestError, match="sandbox id"):
        _scoped_toolbox_url(sandbox_id, direct=None, base="https://tb.invalid/proxy")
