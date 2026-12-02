#!/usr/bin/env python3
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
"""Run: python3 scripts/contract_deployed_test.py"""

from __future__ import annotations

import copy
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
import urllib.error
import urllib.request
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from typing import Any
from unittest import mock

sys.path.insert(0, str(Path(__file__).parent))
import contract_deployed as cd

SCRIPT = Path(__file__).with_name("contract_deployed.py")
ENV = {
    **os.environ,
    "GIT_CONFIG_GLOBAL": os.devnull,
    "GIT_CONFIG_NOSYSTEM": "1",
    "GIT_AUTHOR_NAME": "test",
    "GIT_AUTHOR_EMAIL": "test@example.com",
    "GIT_COMMITTER_NAME": "test",
    "GIT_COMMITTER_EMAIL": "test@example.com",
}
ENV.pop("GITHUB_STEP_SUMMARY", None)

SERVED: dict[str, Any] = {
    "openapi": "3.1.0",
    "info": {"title": "Daytona API", "version": "2.0.0"},
    "servers": [{"url": "/"}],
    "paths": {
        "/sandboxes": {
            "get": {
                "parameters": [
                    {"in": "query", "name": "cursor", "schema": {"type": "string"}},
                    {"in": "query", "name": "limit", "schema": {"type": "integer"}},
                ],
                "security": [{"api_key": []}, {"vm_token": []}, {"sandbox_token": []}],
                "responses": {"200": {"description": "The page."}},
            }
        },
        "/internal": {"post": {"responses": {}}},
    },
    "components": {
        "schemas": {
            "State": {"type": "string", "enum": ["started", "stopped", "gpu_only"]},
            "Sandbox": {
                "type": "object",
                "required": ["id", "state"],
                "properties": {
                    "id": {"type": "string", "description": "The sandbox ID."},
                    "state": {"$ref": "#/components/schemas/State"},
                    "gpu_count": {"type": "integer"},
                },
            },
        }
    },
}

# The public subset of SERVED, as the contract carries it.
PUBLIC: dict[str, Any] = {
    "x-provenance": {"repo": "daytona/clients"},
    "openapi": "3.1.0",
    "info": {"title": "Daytona API", "version": "0.0.0-dev", "license": {"name": "Apache-2.0"}},
    "servers": [{"url": "/", "description": "this deployment"}],
    "paths": {
        "/sandboxes": {
            "get": {
                "parameters": [
                    {"in": "query", "name": "cursor", "schema": {"type": "string"}},
                ],
                "security": [{"api_key": []}, {"sandbox_token": []}, {"sandbox_token": []}],
                "responses": {"200": {"description": "The page."}},
            }
        },
    },
    "components": {
        "schemas": {
            "State": {"type": "string", "enum": ["started"], "x-daytona-open-enum": True},
            "Sandbox": {
                "type": "object",
                "required": ["id", "state"],
                "properties": {
                    "id": {"type": "string", "description": ""},
                    "state": {"$ref": "#/components/schemas/State"},
                },
            },
        }
    },
}


def edited(**changes: Any) -> dict[str, Any]:
    """PUBLIC with `changes` applied: dotted paths to new values (None deletes)."""
    spec = copy.deepcopy(PUBLIC)
    for dotted, value in changes.items():
        *parents, last = dotted.split(".")
        node = spec
        for key in parents:
            node = node.setdefault(key.replace("~", "."), {})
        if value is None:
            del node[last.replace("~", ".")]
        else:
            node[last.replace("~", ".")] = value
    return spec


def missing(new: dict[str, Any], old: dict[str, Any] = PUBLIC, served: dict[str, Any] = SERVED) -> list[str]:
    return cd.missing_from(served, cd.facts(new) - cd.facts(old))


class CompareTest(unittest.TestCase):
    def test_public_subset_of_the_served_document_is_deployed(self) -> None:
        self.assertEqual(cd.missing_from(SERVED, cd.facts(PUBLIC)), [])

    def test_new_operation_is_reported_once_where_it_is_missing(self) -> None:
        new = edited(**{"paths./sandboxes/{id}": {"get": {"responses": {"200": {"description": "One."}}}}})
        self.assertEqual(missing(new), ["paths › /sandboxes/{id}: not deployed"])

    def test_deployed_operation_and_parameter_pass(self) -> None:
        new = edited(**{"paths./internal": {"post": {"responses": {}}}})
        new["paths"]["/sandboxes"]["get"]["parameters"].insert(
            0, {"in": "query", "name": "limit", "schema": {"type": "integer"}}
        )
        self.assertEqual(missing(new), [])

    def test_enum_value_and_property(self) -> None:
        new = edited(**{"components.schemas.State.enum": ["started", "stopped", "paused"]})
        self.assertEqual(missing(new), ['components › schemas › State › enum › [has "paused"]: not deployed'])
        new = edited(**{"components.schemas.Sandbox.properties.gpu_count": {"type": "integer"}})
        self.assertEqual(missing(new), [])
        new = edited(**{"components.schemas.Sandbox.properties.labels": {"type": "object"}})
        self.assertEqual(missing(new), ["components › schemas › Sandbox › properties › labels: not deployed"])

    def test_changed_value_names_the_deployed_one(self) -> None:
        new = edited(**{"components.schemas.Sandbox.properties.id.type": "integer"})
        self.assertEqual(
            missing(new),
            ['components › schemas › Sandbox › properties › id › type: "integer" (deployed: "string")'],
        )

    def test_wording_is_a_notice_on_a_deployed_node(self) -> None:
        new = edited(**{"components.schemas.Sandbox.properties.id.description": "Reworded."})
        self.assertEqual(
            cd.compare(SERVED, cd.facts(new) - cd.facts(PUBLIC)),
            cd.Comparison(
                missing=[],
                reworded=[
                    (
                        'components › schemas › Sandbox › properties › id › description: "Reworded." '
                        '(deployed: "The sandbox ID.")'
                    )
                ],
            ),
        )
        # Text where the deployment has none, on a node it has: a notice too.
        new = edited(**{"components.schemas.State.description": "The state."})
        self.assertEqual(
            cd.compare(SERVED, cd.facts(new) - cd.facts(PUBLIC)),
            cd.Comparison(
                missing=[], reworded=['components › schemas › State › description: "The state." (deployed: none)']
            ),
        )

    def test_wording_does_not_excuse_a_new_node(self) -> None:
        new = edited(**{"components.schemas.Sandbox.properties.labels": {"description": "Labels."}})
        self.assertEqual(
            cd.compare(SERVED, cd.facts(new) - cd.facts(PUBLIC)),
            cd.Comparison(missing=["components › schemas › Sandbox › properties › labels: not deployed"]),
        )

    def test_a_property_named_description_is_structure(self) -> None:
        for schema in ({"type": "string"}, {}):
            new = edited(**{"components.schemas.Sandbox.properties.description": schema})
            self.assertEqual(
                cd.compare(SERVED, cd.facts(new) - cd.facts(PUBLIC)),
                cd.Comparison(missing=["components › schemas › Sandbox › properties › description: not deployed"]),
            )

    def test_an_added_empty_object_is_checked(self) -> None:
        new = copy.deepcopy(PUBLIC)
        new["paths"]["/sandboxes"]["get"]["security"].append({})
        self.assertEqual(missing(new), ["paths › /sandboxes › get › security › [security (none)]: not deployed"])
        served = copy.deepcopy(SERVED)
        served["paths"]["/sandboxes"]["get"]["security"].append({})
        self.assertEqual(missing(new, served=served), [])

    def test_items_sharing_a_key_keep_their_own_facts(self) -> None:
        old = edited(**{"components.schemas.U": {"oneOf": []}})
        served = copy.deepcopy(SERVED)
        served["components"]["schemas"]["U"] = {
            "oneOf": [{"$ref": "#/components/schemas/State", "description": "first"}]
        }
        new = edited(
            **{
                "components.schemas.U": {
                    "oneOf": [
                        {"$ref": "#/components/schemas/State", "description": "first"},
                        {"$ref": "#/components/schemas/State", "nullable": True},
                    ]
                }
            }
        )
        self.assertEqual(
            missing(new, old=old, served=served),
            ["components › schemas › U › oneOf › [$ref #/components/schemas/State]': not deployed"],
        )

    def test_required_member_is_checked(self) -> None:
        new = edited(**{"components.schemas.Sandbox.required": ["id", "state", "labels"]})
        self.assertEqual(missing(new), ['components › schemas › Sandbox › required › [has "labels"]: not deployed'])

    def test_parts_the_public_copy_writes_are_not_compared(self) -> None:
        new = edited(
            **{
                "info.version": "9.9.9",
                "x-provenance.repo": "elsewhere",
                "servers": [{"url": "https://example.invalid"}],
                "components.schemas.State.x-daytona-exact-enum": True,
            }
        )
        self.assertEqual(missing(new), [])

    def test_blanked_description_counts_as_removed(self) -> None:
        old = edited(**{"components.schemas.Sandbox.properties.id.description": "The sandbox ID."})
        self.assertEqual(cd.compare(SERVED, cd.facts(PUBLIC) - cd.facts(old)), cd.Comparison())

    def test_dropped_requirement_of_a_kept_property(self) -> None:
        new = edited(**{"components.schemas.Sandbox.required": ["id"]})
        self.assertEqual(
            cd.dropped_requirements(PUBLIC, new, SERVED),
            [
                (
                    'components › schemas › Sandbox › required: drops "state", but the deployed API requires it '
                    "(restore the requirement, or wait until the deployment drops it)"
                )
            ],
        )
        served = copy.deepcopy(SERVED)
        served["components"]["schemas"]["Sandbox"]["required"] = ["id"]
        self.assertEqual(cd.dropped_requirements(PUBLIC, new, served), [])
        # Dropped together with the property: the public subset.
        new = edited(
            **{"components.schemas.Sandbox.required": ["id"], "components.schemas.Sandbox.properties.state": None}
        )
        self.assertEqual(cd.dropped_requirements(PUBLIC, new, SERVED), [])

    def test_other_removals_from_a_schema_are_not_dropped_requirements(self) -> None:
        # Facts whose last key matches a kept property's name, but that are no
        # `required` member: a scalar list member, a discriminator.
        old = edited(
            **{
                "components.schemas.S": {
                    "properties": {"kind": {"type": "string"}, "a": {"type": "string"}},
                    "discriminator": {"propertyName": "kind"},
                    "x-order": ["a"],
                }
            }
        )
        served = copy.deepcopy(SERVED)
        served["components"]["schemas"]["S"] = {"required": ["a", "kind"]}
        for dropped in ("x-order", "discriminator"):
            new = copy.deepcopy(old)
            del new["components"]["schemas"]["S"][dropped]
            self.assertEqual(cd.kept_requirement_drops(old, new), [], dropped)
            self.assertEqual(cd.dropped_requirements(old, new, served), [], dropped)
        # An object under a key named `required` is not the list.
        old = edited(**{"components.schemas.S": {"properties": {"a": {}}, "x-meta": {"required": {"a": True}}}})
        new = edited(**{"components.schemas.S": {"properties": {"a": {}}, "x-meta": {"required": {}}}})
        self.assertEqual(cd.kept_requirement_drops(old, new), [])
        # A property named `required` (a boolean schema in OpenAPI 3.1) is no flag.
        old = edited(**{"components.schemas.S": {"properties": {"required": True, "a": {}}}})
        new = edited(**{"components.schemas.S": {"properties": {"a": {}}}})
        self.assertEqual(cd.kept_requirement_drops(old, new), [])

    def test_schema_without_properties_drops_no_requirement(self) -> None:
        # `properties` dropped with its `required` entries, or the schema
        # replaced by a `$ref`: nothing is kept, so nothing is dropped.
        old = edited(**{"components.schemas.S": {"type": "object", "required": ["a"], "properties": {"a": {}}}})
        served = copy.deepcopy(SERVED)
        served["components"]["schemas"]["S"] = {"required": ["a"]}
        for schema in ({"type": "object"}, {"$ref": "#/components/schemas/T"}):
            new = edited(**{"components.schemas.S": schema})
            self.assertEqual(cd.kept_requirement_drops(old, new), [], schema)
            self.assertEqual(cd.dropped_requirements(old, new, served), [], schema)

    def test_list_item_keys(self) -> None:
        cases = [
            ({"$ref": "#/r", "name": "n"}, "parameters", "[$ref #/r]"),
            ({"in": "query", "name": "n"}, "parameters", "[query parameter n]"),
            ({"in": "query"}, "parameters", "[3]"),
            ({"in": "query", "name": "n"}, "properties", "[3]"),
            ({"name": "t"}, "tags", "[tag t]"),
            ({"description": "no name"}, "tags", "[3]"),
            ({"name": "t"}, "x-list", "[3]"),
            ({"b": [], "a": []}, "security", "[security a + b]"),
            ({}, "security", "[security (none)]"),
            ({"url": "/u"}, "servers", "[server /u]"),
            ({"description": "no url"}, "servers", "[3]"),
            ({"url": "/u"}, "x-list", "[3]"),
            ("scalar", "parameters", "[3]"),
        ]
        for item, parent, expected in cases:
            self.assertEqual(cd._item_key(item, 3, parent), expected, (item, parent))

    def test_render_only_parts_are_ignored_at_the_top_level_only(self) -> None:
        new = edited(**{"components.schemas.Sandbox.properties.info": {"type": "string"}})
        self.assertEqual(missing(new), ["components › schemas › Sandbox › properties › info: not deployed"])

    def test_only_empty_text_counts_as_absent(self) -> None:
        new = edited(**{"components.schemas.Sandbox.properties.id.default": ""})
        self.assertEqual(missing(new), ["components › schemas › Sandbox › properties › id › default: not deployed"])

    def test_is_text(self) -> None:
        self.assertFalse(cd._is_text(()))
        self.assertTrue(cd._is_text(("description",)))
        self.assertTrue(cd._is_text(("paths", "/a", "summary")))
        self.assertFalse(cd._is_text(("components", "schemas", "S", "properties", "description")))
        self.assertFalse(cd._is_text(("components", "schemas", "S", "title")))

    def test_deployed_scalar_where_the_contract_has_an_object(self) -> None:
        served = copy.deepcopy(SERVED)
        served["components"]["schemas"]["Sandbox"]["additionalProperties"] = True
        new = edited(**{"components.schemas.Sandbox.additionalProperties": {"type": "string"}})
        self.assertEqual(
            missing(new, served=served),
            ["components › schemas › Sandbox › additionalProperties › type: not deployed"],
        )

    def test_deployed_object_where_the_contract_has_a_scalar(self) -> None:
        served = copy.deepcopy(SERVED)
        served["components"]["schemas"]["Sandbox"]["additionalProperties"] = {"type": "string"}
        new = edited(**{"components.schemas.Sandbox.additionalProperties": True})
        self.assertEqual(
            missing(new, served=served),
            ["components › schemas › Sandbox › additionalProperties: true (deployed: an object or list)"],
        )

    def test_at(self) -> None:
        tree = {"a": {"b": "text"}}
        self.assertEqual(cd._at(tree, ("a", "b")), "text")
        self.assertIsNone(cd._at(tree, ("a", "b", "t")))
        self.assertIsNone(cd._at(tree, ("a", "c")))

    def test_top_level_scalars_are_not_dropped_requirements(self) -> None:
        # One-key paths: a changed `openapi` version, a deleted top-level scalar.
        old = edited(**{"x-note": "a", "x-flag": True})
        for new in (edited(**{"openapi": "3.1.1", "x-note": "a", "x-flag": True}), PUBLIC):
            self.assertEqual(cd.kept_requirement_drops(old, new), [])
            self.assertEqual(cd.dropped_requirements(old, new, SERVED), [])

    def test_dropped_required_flag_of_a_parameter_or_body(self) -> None:
        old = copy.deepcopy(PUBLIC)
        old["paths"]["/sandboxes"]["get"]["parameters"][0]["required"] = True
        old["paths"]["/sandboxes"]["get"]["requestBody"] = {"required": True, "content": {}}
        served = copy.deepcopy(SERVED)
        served["paths"]["/sandboxes"]["get"]["parameters"][0]["required"] = True
        served["paths"]["/sandboxes"]["get"]["requestBody"] = {"required": True, "content": {}}
        new = copy.deepcopy(old)
        del new["paths"]["/sandboxes"]["get"]["parameters"][0]["required"]
        del new["paths"]["/sandboxes"]["get"]["requestBody"]["required"]
        suffix = ", but the deployed API requires it (restore the requirement, or wait until the deployment drops it)"
        self.assertEqual(
            cd.dropped_requirements(old, new, served),
            [
                "paths › /sandboxes › get › parameters › [query parameter cursor]: no longer required" + suffix,
                "paths › /sandboxes › get › requestBody: no longer required" + suffix,
            ],
        )
        # Not required by the deployment either: fine.
        self.assertEqual(cd.dropped_requirements(old, new, SERVED), [])
        # Only a real `true` in the deployed document counts, not any truthy value.
        odd = copy.deepcopy(served)
        odd["paths"]["/sandboxes"]["get"]["parameters"][0]["required"] = "yes"
        odd["paths"]["/sandboxes"]["get"]["requestBody"]["required"] = 1
        self.assertEqual(cd.dropped_requirements(old, new, odd), [])
        # Dropped with the parameter itself: the public subset.
        gone = copy.deepcopy(new)
        gone["paths"]["/sandboxes"]["get"]["parameters"] = []
        del gone["paths"]["/sandboxes"]["get"]["requestBody"]
        self.assertEqual(cd.kept_requirement_drops(old, gone), [])
        # Dropping `required: false` changes nothing.
        optional = copy.deepcopy(old)
        optional["paths"]["/sandboxes"]["get"]["parameters"][0]["required"] = False
        optional["paths"]["/sandboxes"]["get"]["requestBody"]["required"] = False
        self.assertEqual(cd.dropped_requirements(optional, new, served), [])
        # Set to false: an addition the comparison reports, not a second line.
        false = copy.deepcopy(old)
        false["paths"]["/sandboxes"]["get"]["parameters"][0]["required"] = False
        self.assertEqual(cd.kept_requirement_drops(old, false), [])
        self.assertEqual(
            cd.compare(served, cd.facts(false) - cd.facts(old)).missing,
            ["paths › /sandboxes › get › parameters › [query parameter cursor] › required: false (deployed: true)"],
        )

    def test_removals_add_nothing(self) -> None:
        new = edited(**{"paths./sandboxes": None, "components.schemas.State.enum": []})
        self.assertEqual(missing(new), [])

    def test_list_of_objects_without_a_name_is_positional(self) -> None:
        old = edited(**{"components.schemas.U": {"oneOf": [{"type": "string"}]}})
        served = copy.deepcopy(SERVED)
        served["components"]["schemas"]["U"] = {"oneOf": [{"type": "string"}, {"type": "integer"}]}
        new = edited(**{"components.schemas.U": {"oneOf": [{"type": "string"}, {"type": "integer"}]}})
        self.assertEqual(missing(new, old=old, served=served), [])
        new = edited(**{"components.schemas.U": {"oneOf": [{"type": "string"}, {"type": "boolean"}]}})
        self.assertEqual(
            missing(new, old=old, served=served),
            ['components › schemas › U › oneOf › [1] › type: "boolean" (deployed: "integer")'],
        )


class Repo:
    def __init__(self, root: Path) -> None:
        self.root = root
        self.git("init", "-q", "-b", "main")
        (root / "contract").mkdir()
        self.write("api-openapi.json", PUBLIC)
        self.write("toolbox-openapi.json", {"paths": {}})
        self.write("proxy-errors.json", {"codes": []})
        self.commit("base")

    def git(self, *args: str, check: bool = True) -> str:
        return subprocess.run(
            ["git", *args], cwd=self.root, env=ENV, check=check, capture_output=True, text=True
        ).stdout

    def write(self, name: str, content: Any) -> None:
        (self.root / "contract" / name).write_text(json.dumps(content, indent=2))

    def commit(self, message: str) -> None:
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)


class CheckTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.repo = Repo(Path(tmp.name))
        cwd = os.getcwd()
        os.chdir(self.repo.root)
        self.addCleanup(os.chdir, cwd)
        self.fetches = 0
        self.bot_bases: list[str] = []

    def served(self) -> Any:
        self.fetches += 1
        return SERVED

    def run_check(self, bot: set[str] | None = None) -> cd.Outcome:
        def bot_files(base: str) -> set[str]:
            self.bot_bases.append(base)
            return bot or set()

        return cd.check("main", "HEAD", self.served, bot_files)

    def test_no_contract_change(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        (self.repo.root / "README.md").write_text("x")
        self.repo.commit("docs")
        outcome = self.run_check()
        self.assertEqual((outcome.passed, outcome.failed, self.fetches), ([], [], 0))

    def test_deployed_addition_passes(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["started", "stopped"]}))
        self.repo.commit("add stopped")
        outcome = self.run_check()
        self.assertEqual(outcome.failed, [])
        self.assertEqual(outcome.notices, [])
        self.assertEqual(outcome.passed, ["contract/api-openapi.json: every addition is deployed (API version 2.0.0)"])

    def test_undeployed_addition_fails(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["started", "paused"]}))
        self.repo.commit("add paused")
        outcome = self.run_check()
        self.assertEqual(len(outcome.failed), 1)
        self.assertIn("1 change(s) the deployed API does not serve", outcome.failed[0])
        self.assertIn('State › enum › [has "paused"]: not deployed', outcome.failed[0])

    def test_removal_passes_without_reading_the_deployment(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write(
            "api-openapi.json",
            edited(
                **{
                    "components.schemas.Sandbox.type": None,
                    "components.schemas.Sandbox.required": ["id"],
                    "components.schemas.Sandbox.properties.state": None,
                }
            ),
        )
        self.repo.commit("drop")
        outcome = self.run_check()
        self.assertEqual(
            (outcome.passed, outcome.failed),
            (["contract/api-openapi.json: adds nothing the deployment could lack"], []),
        )
        self.assertEqual(self.fetches, 0)

    def test_dropped_requirement_fails(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("api-openapi.json", edited(**{"components.schemas.Sandbox.required": ["id"]}))
        self.repo.commit("drop")
        outcome = self.run_check()
        self.assertEqual(len(outcome.undeployed), 1)
        self.assertIn('drops "state", but the deployed API requires it', outcome.undeployed[0])

    def test_reworded_description_passes_with_a_notice(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write(
            "api-openapi.json", edited(**{"components.schemas.Sandbox.properties.id.description": "Reworded."})
        )
        self.repo.commit("reword")
        outcome = self.run_check()
        self.assertEqual(outcome.failed, [])
        self.assertEqual(len(outcome.notices), 1)
        self.assertIn("1 text(s) worded differently from the deployment", outcome.notices[0])
        self.assertEqual(outcome.passed, ["contract/api-openapi.json: every addition is deployed (API version 2.0.0)"])

    def test_only_the_branch_own_changes_count(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        (self.repo.root / "README.md").write_text("x")
        self.repo.commit("docs")
        self.repo.git("checkout", "-q", "main")
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["started", "paused"]}))
        self.repo.write("toolbox-openapi.json", {"paths": {"/x": {}}})
        self.repo.commit("main moves on")
        self.repo.git("checkout", "-q", "feature")
        outcome = self.run_check()
        self.assertEqual((outcome.passed, outcome.failed), ([], []))

    def test_unpublished_files_pass_only_as_the_bot_refresh(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("toolbox-openapi.json", {"paths": {"/files": {}}})
        self.repo.write("sandbox-events-protocol.json", {"version": 2})
        self.repo.commit("hand edit")
        outcome = self.run_check()
        self.assertEqual(
            outcome.failed,
            [
                "contract/sandbox-events-protocol.json: changed by hand",
                "contract/toolbox-openapi.json: changed by hand",
            ],
        )
        outcome = self.run_check(bot={"contract/toolbox-openapi.json"})
        self.assertEqual(len(outcome.failed), 1)
        self.assertIn("sandbox-events-protocol.json", outcome.failed[0])
        # Asked with the merge base, not the base name.
        self.assertEqual(set(self.bot_bases), {self.repo.git("rev-parse", "main").strip()})
        self.assertEqual(
            outcome.passed, ["contract/toolbox-openapi.json: the automated contract refresh, published once deployed"]
        )

    def test_api_contract_is_checked_even_for_the_bot(self) -> None:
        self.repo.git("checkout", "-q", "-b", "bot/contract-api")
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["started", "paused"]}))
        self.repo.commit("refresh")
        outcome = self.run_check(bot={"contract/api-openapi.json"})
        self.assertEqual(len(outcome.failed), 1)

    def test_new_api_contract_is_checked_whole(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        (self.repo.root / "contract" / "api-openapi.json").unlink()
        self.repo.commit("no api contract")
        self.repo.git("checkout", "-q", "-b", "add")
        self.repo.write("api-openapi.json", PUBLIC)
        self.repo.commit("add it")
        outcome = cd.check("feature", "HEAD", self.served, lambda _base: set())
        self.assertEqual(outcome.failed, [])
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["paused"]}))
        self.repo.commit("add it, not deployed")
        outcome = cd.check("feature", "HEAD", self.served, lambda _base: set())
        self.assertEqual(len(outcome.undeployed), 1)
        self.assertIn('[has "paused"]: not deployed', outcome.undeployed[0])

    def test_deleted_api_contract_fails(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        (self.repo.root / "contract" / "api-openapi.json").unlink()
        self.repo.commit("delete")
        self.assertEqual(self.run_check().failed, ["contract/api-openapi.json: deleted"])

    def test_unreadable_deployment_fails(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["started", "paused"]}))
        self.repo.commit("add paused")

        def served() -> Any:
            raise cd.FetchError("could not read https://api.example.invalid/openapi.json: HTTP 503")

        outcome = cd.check("main", "HEAD", served, lambda _base: set())
        self.assertEqual(
            outcome.failed,
            [
                (
                    "contract/api-openapi.json: could not read https://api.example.invalid/openapi.json: "
                    "HTTP 503; re-run this check later"
                )
            ],
        )

    def test_main_end_to_end(self) -> None:
        served = self.repo.root.parent / f"{self.repo.root.name}-served.json"
        served.write_text(json.dumps(SERVED))
        self.addCleanup(served.unlink)
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["started", "stopped"]}))
        self.repo.commit("deployed")
        run = [sys.executable, str(SCRIPT), "--base", "main", "--head", "HEAD", "--served-spec", str(served)]
        done = subprocess.run(run, check=False, cwd=self.repo.root, env=ENV, capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("matches the deployed API", done.stdout)
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["started", "paused"]}))
        self.repo.commit("not deployed")
        done = subprocess.run(run, check=False, cwd=self.repo.root, env=ENV, capture_output=True, text=True)
        self.assertEqual(done.returncode, 1)
        self.assertIn("::error::contract/api-openapi.json: 1 change(s)", done.stdout)
        self.assertIn("contract-ahead-of-deploy", done.stdout)


class MainWithPullRequestTest(unittest.TestCase):
    """main() with --pr, through a stand-in `gh` on PATH."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        (Path(tmp.name) / "repo").mkdir()
        self.repo = Repo(Path(tmp.name) / "repo")
        self.bin = Path(tmp.name) / "bin"
        self.bin.mkdir()
        gh = self.bin / "gh"
        gh.write_text('#!/bin/sh\necho "$*" >> "$FAKE_GH_LOG"\nprintf "%s" "$FAKE_GH_OUT"\nexit "$FAKE_GH_RC"\n')
        gh.chmod(0o755)
        self.log = Path(tmp.name) / "gh.log"
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("toolbox-openapi.json", {"paths": {"/files": {}}})
        self.repo.commit("hand edit")

    def run_main(self, out: str, rc: int = 0) -> subprocess.CompletedProcess[str]:
        env = {
            **ENV,
            "PATH": f"{self.bin}{os.pathsep}{ENV['PATH']}",
            "GITHUB_REPOSITORY": "daytona/clients",
            "FAKE_GH_LOG": str(self.log),
            "FAKE_GH_OUT": out,
            "FAKE_GH_RC": str(rc),
        }
        args = ["--base=main", "--head=HEAD", "--pr=7", "--pr-author=someone", "--pr-head-repo=daytona/clients"]
        args += ["--pr-head-ref=feature", f"--pr-head-sha={'a' * 40}"]
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            check=False,
            cwd=self.repo.root,
            env=env,
            capture_output=True,
            text=True,
        )

    def test_override_label(self) -> None:
        done = self.run_main(json.dumps([{"name": cd.OVERRIDE_LABEL}]))
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("::warning::contract/toolbox-openapi.json: changed by hand", done.stdout)
        self.assertEqual(self.log.read_text(), "api repos/daytona/clients/issues/7/labels?per_page=100\n")

    def test_other_labels(self) -> None:
        done = self.run_main(json.dumps([{"name": "enhancement"}]))
        self.assertEqual(done.returncode, 1)
        self.assertIn("::error::contract/toolbox-openapi.json: changed by hand", done.stdout)
        self.assertIn("re-running does not help", done.stdout)
        self.assertNotIn("Re-run this check once", done.stdout)

    def test_a_passing_change_reads_no_labels(self) -> None:
        self.repo.git("reset", "-q", "--hard", "main")
        (self.repo.root / "README.md").write_text("x")
        self.repo.commit("docs")
        done = self.run_main(json.dumps([{"name": cd.OVERRIDE_LABEL}]))
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertFalse(self.log.exists())

    def test_without_a_pull_request(self) -> None:
        run = [sys.executable, str(SCRIPT), "--base=main", "--head=HEAD"]
        done = subprocess.run(run, check=False, cwd=self.repo.root, env=ENV, capture_output=True, text=True)
        self.assertEqual(done.returncode, 1)
        self.assertIn("::error::contract/toolbox-openapi.json: changed by hand", done.stdout)
        self.assertNotIn("Traceback", done.stderr)

    def test_github_failure_is_a_clear_error(self) -> None:
        done = self.run_main("", rc=1)
        self.assertEqual(done.returncode, 1)
        self.assertIn("::error::gh api repos/daytona/clients/issues/7/labels failed", done.stdout)
        self.assertNotIn("Traceback", done.stderr)


class MainInProcessTest(unittest.TestCase):
    """main() as the workflow runs it: no --served-spec, `gh` for the pull request."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.repo = Repo(Path(tmp.name))
        cwd = os.getcwd()
        os.chdir(self.repo.root)
        self.addCleanup(os.chdir, cwd)
        env = mock.patch.dict(os.environ, {"GITHUB_REPOSITORY": "daytona/clients"})
        env.start()
        self.addCleanup(env.stop)
        os.environ.pop("GITHUB_STEP_SUMMARY", None)
        self.urls: list[str] = []
        self.gh_calls: list[str] = []
        self.logins: dict[str, str] = {}  # commit message -> login; the bot by default

    def fetch(self, url: str) -> Any:
        self.urls.append(url)
        return SERVED

    def gh(self, endpoint: str) -> Any:
        self.gh_calls.append(endpoint)
        if endpoint.startswith("repos/daytona/clients/commits/"):
            message = self.repo.git("log", "-1", "--format=%s", endpoint.rpartition("/")[2]).strip()
            login = self.logins.get(message, "daytonaBot")
            return {"author": {"login": login}, "committer": {"login": login}}
        if endpoint.startswith("repos/daytona/clients/issues/7/labels"):
            return []
        raise AssertionError(endpoint)

    def main(self, *args: str) -> tuple[int, str]:
        out = io.StringIO()
        with (
            mock.patch.object(cd, "fetch_served_spec", self.fetch),
            mock.patch.object(cd, "gh_api", self.gh),
            redirect_stdout(out),
        ):
            status = cd.main(["--base=main", "--head=HEAD", *args])
        return status, out.getvalue()

    def pr_args(self, author: str, ref: str) -> list[str]:
        return [
            "--pr=7",
            f"--pr-author={author}",
            "--pr-head-repo=daytona/clients",
            f"--pr-head-ref={ref}",
            f"--pr-head-sha={self.sha('HEAD')}",
        ]

    def sha(self, rev: str) -> str:
        return self.repo.git("rev-parse", rev).strip()

    def test_reads_the_deployment_from_the_api_url(self) -> None:
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("api-openapi.json", edited(**{"components.schemas.State.enum": ["started", "stopped"]}))
        self.repo.commit("deployed")
        status, out = self.main()
        self.assertEqual(status, 0, out)
        self.assertEqual(self.urls, [cd.DEFAULT_API_URL])
        status, out = self.main("--api-url=https://api.example.invalid")
        self.assertEqual(status, 0, out)
        self.assertIn("every addition is deployed (API version 2.0.0)", out)
        self.assertEqual(self.urls, [cd.DEFAULT_API_URL, "https://api.example.invalid"])

    def test_bot_refresh_through_main(self) -> None:
        self.repo.git("checkout", "-q", "-b", "bot/contract-toolbox")
        self.repo.write("toolbox-openapi.json", {"paths": {"/files": {}}})
        self.repo.commit("refresh")
        status, out = self.main(*self.pr_args("daytonaBot", "bot/contract-toolbox"))
        self.assertEqual(status, 0, out)
        self.assertIn("ok: contract/toolbox-openapi.json: the automated contract refresh", out)
        self.assertEqual(self.gh_calls, [f"repos/daytona/clients/commits/{self.sha('HEAD')}"])
        self.assertEqual(self.urls, [])

    def test_every_commit_that_changes_the_file_must_be_the_bot(self) -> None:
        self.repo.git("checkout", "-q", "-b", "bot/contract-toolbox")
        self.repo.write("toolbox-openapi.json", {"paths": {"/by-hand": {}}})
        self.repo.commit("a person's edit")
        (self.repo.root / "README.md").write_text("sdk work")
        self.repo.commit("a person's commit that leaves the file alone")
        self.repo.write("toolbox-openapi.json", {"paths": {"/by-hand": {}, "/files": {}}})
        self.repo.commit("bot refresh on top")
        self.logins = {"a person's edit": "someone", "a person's commit that leaves the file alone": "someone"}
        status, out = self.main(*self.pr_args("daytonaBot", "bot/contract-toolbox"))
        self.assertEqual(status, 1, out)
        self.assertIn("::error::contract/toolbox-openapi.json: changed by hand", out)
        # Newest first; the earlier edit by a person is found.
        self.assertEqual(
            self.gh_calls[:2],
            [
                f"repos/daytona/clients/commits/{self.sha('HEAD')}",
                f"repos/daytona/clients/commits/{self.sha('HEAD~2')}",
            ],
        )
        # Only the commits that change the file count: with the bot's edit
        # the only one, a person's other commit does not take it out.
        self.logins = {"a person's commit that leaves the file alone": "someone"}
        self.gh_calls.clear()
        status, out = self.main(*self.pr_args("daytonaBot", "bot/contract-toolbox"))
        self.assertEqual(status, 0, out)
        self.assertEqual(
            self.gh_calls,
            [
                f"repos/daytona/clients/commits/{self.sha('HEAD')}",
                f"repos/daytona/clients/commits/{self.sha('HEAD~2')}",
            ],
        )

    def test_a_shallow_history_is_a_clear_error(self) -> None:
        self.repo.git("checkout", "-q", "-b", "bot/contract-toolbox")
        self.repo.write("toolbox-openapi.json", {"paths": {"/files": {}}})
        self.repo.commit("refresh")
        with mock.patch.object(cd, "commits_touching", side_effect=cd.HistoryError("the checkout is shallow")):
            status, out = self.main(*self.pr_args("daytonaBot", "bot/contract-toolbox"))
        self.assertEqual(status, 1)
        self.assertIn("::error::the checkout is shallow; check out the full history (fetch-depth: 0)", out)
        self.assertNotIn("re-run", out)

    def test_bot_provenance_is_read_once(self) -> None:
        # The toolbox refresh branch also touching the proxy catalog: one
        # commits lookup for both files, and the proxy change is a hand change.
        self.repo.git("checkout", "-q", "-b", "bot/contract-toolbox")
        self.repo.write("toolbox-openapi.json", {"paths": {"/files": {}}})
        self.repo.write("proxy-errors.json", {"codes": [1]})
        self.repo.commit("refresh and a hand edit")
        status, out = self.main(*self.pr_args("daytonaBot", "bot/contract-toolbox"))
        self.assertEqual(status, 1, out)
        self.assertIn("ok: contract/toolbox-openapi.json: the automated contract refresh", out)
        self.assertIn("::error::contract/proxy-errors.json: changed by hand", out)
        self.assertEqual(
            self.gh_calls,
            [f"repos/daytona/clients/commits/{self.sha('HEAD')}", "repos/daytona/clients/issues/7/labels?per_page=100"],
        )

    def test_pr_needs_the_repository(self) -> None:
        del os.environ["GITHUB_REPOSITORY"]
        err = io.StringIO()
        with redirect_stderr(err), self.assertRaises(SystemExit) as exit_:
            self.main(*self.pr_args("someone", "feature"))
        self.assertEqual(exit_.exception.code, 2)
        self.assertIn("--pr needs GITHUB_REPOSITORY", err.getvalue())
        self.assertEqual(self.gh_calls, [])


class ReportTest(unittest.TestCase):
    def run_report(self, outcome: cd.Outcome, overridden: bool) -> tuple[int, str, str, str]:
        with tempfile.TemporaryDirectory() as tmp:
            summary = Path(tmp) / "summary.md"
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                status = cd.report(outcome, overridden, str(summary))
            return status, out.getvalue(), err.getvalue(), summary.read_text()

    def test_failure(self) -> None:
        status, out, _, summary = self.run_report(cd.Outcome(undeployed=["a: one\n  - b: 100%"]), False)
        self.assertEqual(status, 1)
        self.assertIn("::error::a: one%0A  - b: 100%25", out)
        self.assertIn("Re-run this check once the change is deployed", out)
        self.assertNotIn("re-running does not help", out)
        self.assertIn("- ❌ a: one\n    - b: 100%", summary)

    def test_both_kinds_of_failure_get_their_guidance(self) -> None:
        status, out, _, _ = self.run_report(cd.Outcome(undeployed=["a"], unverifiable=["b"]), False)
        self.assertEqual(status, 1)
        self.assertIn("Re-run this check once the change is deployed", out)
        self.assertIn("re-running does not help", out)

    def test_notice(self) -> None:
        status, out, _, summary = self.run_report(cd.Outcome(passed=["a"], notices=["n: one\n  - x"]), False)
        self.assertEqual(status, 0)
        self.assertIn("::notice::n: one%0A  - x", out)
        self.assertIn("- ℹ️ n: one\n    - x", summary)

    def test_override_is_a_visible_warning(self) -> None:
        status, out, _, summary = self.run_report(cd.Outcome(unverifiable=["a: one"]), True)
        self.assertEqual(status, 0)
        self.assertIn("::warning::a: one", out)
        self.assertIn("::warning::The `contract-ahead-of-deploy` label is set", out)
        self.assertIn("- ⚠️ a: one", summary)

    def test_pass(self) -> None:
        status, out, _, summary = self.run_report(cd.Outcome(passed=["a: fine"]), False)
        self.assertEqual(status, 0)
        self.assertIn("ok: a: fine", out)
        self.assertIn("- ✅ a: fine", summary)


class BulletedTest(unittest.TestCase):
    def test_long_lists_are_cut(self) -> None:
        lines = [f"l{i}" for i in range(cd.MAX_REPORTED + 2)]
        self.assertTrue(cd._bulleted(lines).endswith("  - l39\n  … and 2 more"))
        self.assertEqual(cd._bulleted(lines[: cd.MAX_REPORTED]).count("\n"), cd.MAX_REPORTED - 1)
        self.assertNotIn("more", cd._bulleted(lines[: cd.MAX_REPORTED]))


class BotRefreshTest(unittest.TestCase):
    """bot_refresh_files with the commits that change the file given."""

    def pr(self, commits: dict[str, tuple[Any, Any]] | None = None, **fields: str) -> cd.PullRequest:
        """`commits`: sha -> (author, committer) as GitHub returns them, newest first."""
        values = {
            "number": "7",
            "author": "daytonaBot",
            "head_repo": "daytona/clients",
            "head_ref": "bot/contract-toolbox",
            "head_sha": "h" * 40,
            "repo": "daytona/clients",
        }
        values.update(fields)
        self.commits = {"c1": ({"login": "daytonaBot"}, {"login": "daytonaBot"})} if commits is None else commits
        self.calls: list[str] = []
        self.touching: list[tuple[str, str, str]] = []

        def gh(endpoint: str) -> Any:
            self.calls.append(endpoint)
            if endpoint.startswith("repos/daytona/clients/commits/"):
                author, committer = self.commits[endpoint.rpartition("/")[2]]
                return {"author": author, "committer": committer}
            if endpoint.startswith("repos/daytona/clients/issues/7/labels"):
                return [{"name": "enhancement"}, {"name": cd.OVERRIDE_LABEL}]
            raise AssertionError(endpoint)

        return cd.PullRequest(gh=gh, **values)

    def refresh(self, pr: cd.PullRequest) -> set[str]:
        def touching(base: str, head: str, path: str) -> list[str]:
            self.touching.append((base, head, path))
            return list(self.commits)

        with mock.patch.object(cd, "commits_touching", touching):
            return cd.bot_refresh_files(pr, "b" * 40)

    def test_bot_refresh(self) -> None:
        bot = ({"login": "daytonaBot"}, {"login": "daytonaBot"})
        pr = self.pr({"c2": bot, "c1": bot})
        self.assertEqual(self.refresh(pr), {"contract/toolbox-openapi.json"})
        self.assertEqual(self.touching, [("b" * 40, "h" * 40, "contract/toolbox-openapi.json")])
        self.assertEqual(self.calls, ["repos/daytona/clients/commits/c2", "repos/daytona/clients/commits/c1"])

    def test_an_earlier_commit_by_a_person(self) -> None:
        bot = ({"login": "daytonaBot"}, {"login": "daytonaBot"})
        person = ({"login": "someone"}, {"login": "someone"})
        self.assertEqual(self.refresh(self.pr({"c2": bot, "c1": person})), set())

    def test_not_a_bot_refresh(self) -> None:
        self.assertEqual(self.refresh(self.pr(author="someone")), set())
        self.assertEqual(self.refresh(self.pr(head_repo="someone/clients")), set())
        self.assertEqual(self.refresh(self.pr(head_ref="bot/contract-events")), set())
        self.assertEqual(self.refresh(self.pr(head_ref="feature")), set())
        self.assertEqual(self.touching, [])
        self.assertEqual(self.refresh(self.pr({"c1": ({"login": "someone"}, {"login": "someone"})})), set())
        self.assertEqual(self.refresh(self.pr({"c1": ({"login": "daytonaBot"}, {"login": "someone"})})), set())
        self.assertEqual(self.refresh(self.pr({"c1": ({"login": "someone"}, {"login": "daytonaBot"})})), set())

    def test_no_commit_is_no_refresh(self) -> None:
        self.assertEqual(self.refresh(self.pr({})), set())
        self.assertEqual(self.calls, [])

    def test_commit_without_a_github_account(self) -> None:
        # GitHub answers `author: null` for an email no account owns.
        pr = self.pr({"c1": (None, None)})
        self.assertEqual(pr.commit_logins("c1"), ("", ""))
        self.assertEqual(self.refresh(pr), set())

    def test_labels_are_read_once(self) -> None:
        pr = self.pr()
        self.assertIn(cd.OVERRIDE_LABEL, pr.labels())
        self.assertIn(cd.OVERRIDE_LABEL, pr.labels())
        self.assertEqual(self.calls, ["repos/daytona/clients/issues/7/labels?per_page=100"])


class CommitsTouchingTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        (self.tmp / "repo").mkdir()
        self.repo = Repo(self.tmp / "repo")
        self.repo.git("checkout", "-q", "-b", "feature")
        self.repo.write("toolbox-openapi.json", {"paths": {"/a": {}}})
        self.repo.commit("one")
        (self.repo.root / "README.md").write_text("x")
        self.repo.commit("other file")
        self.repo.write("toolbox-openapi.json", {"paths": {"/b": {}}})
        self.repo.commit("two")
        self.cwd = os.getcwd()
        self.addCleanup(os.chdir, self.cwd)

    def test_lists_the_commits_that_change_the_file(self) -> None:
        os.chdir(self.repo.root)
        main = self.repo.git("rev-parse", "main").strip()
        expected = [self.repo.git("rev-parse", rev).strip() for rev in ("HEAD", "HEAD~2")]
        self.assertEqual(cd.commits_touching(main, "HEAD", "contract/toolbox-openapi.json"), expected)
        self.assertEqual(cd.commits_touching(main, "HEAD", "contract/router-errors.json"), [])

    def merge_main_into_feature(self, resolve_by_hand: bool) -> None:
        self.repo.git("checkout", "-q", "main")
        if resolve_by_hand:
            self.repo.write("toolbox-openapi.json", {"paths": {"/main": {}}})
        else:
            (self.repo.root / "OTHER.md").write_text("main moves on")
        self.repo.commit("main moves on")
        self.repo.git("checkout", "-q", "feature")
        self.repo.git("merge", "-q", "--no-ff", "--no-commit", "main", check=False)
        if resolve_by_hand:
            self.repo.write("toolbox-openapi.json", {"paths": {"/b": {}, "/main": {}}})
        self.repo.commit("update branch")

    def test_a_merge_from_main_that_leaves_the_file_alone_does_not_count(self) -> None:
        os.chdir(self.repo.root)
        self.merge_main_into_feature(resolve_by_hand=False)
        base = self.repo.git("rev-parse", "main").strip()
        expected = [self.repo.git("rev-parse", rev).strip() for rev in ("HEAD^1", "HEAD^1~2")]
        self.assertEqual(cd.commits_touching(base, "HEAD", "contract/toolbox-openapi.json"), expected)

    def test_a_merge_that_resolves_the_file_by_hand_counts(self) -> None:
        os.chdir(self.repo.root)
        self.merge_main_into_feature(resolve_by_hand=True)
        base = self.repo.git("rev-parse", "main").strip()
        found = cd.commits_touching(base, "HEAD", "contract/toolbox-openapi.json")
        self.assertEqual(found[0], self.repo.git("rev-parse", "HEAD").strip())

    def test_refuses_a_shallow_history(self) -> None:
        shallow = self.tmp / "shallow"
        subprocess.run(
            ["git", "clone", "-q", "--depth=1", "--branch=feature", self.repo.root.as_uri(), str(shallow)],
            check=True,
            env=ENV,
            capture_output=True,
        )
        os.chdir(shallow)
        with self.assertRaisesRegex(cd.HistoryError, "shallow"):
            cd.commits_touching("HEAD", "HEAD", "contract/toolbox-openapi.json")


class FakeResponse(io.BytesIO):
    def __enter__(self) -> FakeResponse:  # noqa: PYI034 (typing.Self needs Python 3.11)
        return self

    def __exit__(self, *args: object) -> None:
        self.close()


class FetchTest(unittest.TestCase):
    def fetch(self, answers: list[Any]) -> tuple[Any, list[float]]:
        sleeps: list[float] = []
        opener = mock.Mock()

        def open_(request: Any, timeout: float) -> FakeResponse:
            self.assertEqual(request.full_url, "https://api.example.invalid/openapi.json")
            answer = answers.pop(0)
            if isinstance(answer, BaseException):
                raise answer
            return FakeResponse(answer)

        opener.open.side_effect = open_
        with mock.patch.object(urllib.request, "build_opener", return_value=opener):
            return cd.fetch_served_spec("https://api.example.invalid/", sleeps.append), sleeps

    def http_error(self, code: int) -> urllib.error.HTTPError:
        return urllib.error.HTTPError("https://api.example.invalid/openapi.json", code, "x", None, None)  # type: ignore[arg-type]

    def test_retries_server_errors(self) -> None:
        spec, sleeps = self.fetch([self.http_error(503), urllib.error.URLError("reset"), json.dumps(SERVED).encode()])
        self.assertEqual(spec, SERVED)
        self.assertEqual(sleeps, [5, 10])

    def test_gives_up(self) -> None:
        with self.assertRaisesRegex(cd.FetchError, "could not read .*: HTTP 404"):
            self.fetch([self.http_error(404)])
        with self.assertRaisesRegex(cd.FetchError, "could not read .*: HTTP 502"):
            self.fetch([self.http_error(502)] * 3)

    def test_retries_every_5xx(self) -> None:
        spec, sleeps = self.fetch([self.http_error(500), json.dumps(SERVED).encode()])
        self.assertEqual((spec, sleeps), (SERVED, [5]))

    def test_a_document_of_exactly_the_cap_is_read(self) -> None:
        body = json.dumps(SERVED).encode()
        with mock.patch.object(cd, "MAX_SPEC_BYTES", len(body)):
            self.assertEqual(self.fetch([body])[0], SERVED)

    def test_retries_rate_limits(self) -> None:
        spec, sleeps = self.fetch([self.http_error(429), json.dumps(SERVED).encode()])
        self.assertEqual((spec, sleeps), (SERVED, [5]))

    def test_refuses_bad_documents(self) -> None:
        with self.assertRaisesRegex(cd.FetchError, "not JSON"):
            self.fetch([b"<html>"])
        with self.assertRaisesRegex(cd.FetchError, "not an OpenAPI document"):
            self.fetch([b"[]"])
        with self.assertRaisesRegex(cd.FetchError, "not an OpenAPI document"):
            self.fetch([b'{"openapi": "3.1.0"}'])
        with mock.patch.object(cd, "MAX_SPEC_BYTES", 10), self.assertRaisesRegex(cd.FetchError, "larger than"):
            self.fetch([json.dumps(SERVED).encode()])

    def test_https_only(self) -> None:
        with self.assertRaisesRegex(cd.FetchError, "must be https"):
            cd.fetch_served_spec("http://api.example.invalid")


if __name__ == "__main__":
    unittest.main()
