#!/usr/bin/env python3
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
"""Check that a pull request's contract change is what the deployed API serves.

Usage: contract_deployed.py --base REV --head REV [options]

Lists the contract/*.json files that differ between --base and --head, then:

- contract/api-openapi.json: every structural thing the change adds (an
  operation, a parameter, a schema, a property, an enum value, a `required`
  member, an error code, a changed type or `$ref`) must be present, the same,
  in the OpenAPI document the deployed API publishes at
  <api-url>/openapi.json. The committed contract is a public subset of that
  document, so only additions are checked, plus dropped requirements: a
  `required` member dropped from a schema that keeps the property, or
  `required: true` dropped from a parameter or request body that stays,
  while the deployment still requires it. Wording (`description`, `summary`) is not held to the
  deployment, which rewords it often: added or changed text on a node the
  deployment has is reported as a notice, never a failure, and an empty one
  counts as absent. The few parts the public copy writes itself (`info`, the
  top-level `servers`, `x-provenance`, the `x-daytona-open-enum` /
  `x-daytona-exact-enum` tags) are not compared. Lists of objects are matched
  by `$ref`, parameter name, tag name, security scheme or server URL where
  they have one, otherwise by position; lists of values (enums, `required`)
  as sets.
- every other contract file (the toolbox spec, the proxy and router error
  catalogs, the sandbox events protocol, the relay MAC vectors): the
  deployment publishes nothing to compare it with, so a change passes only as
  the automated contract refresh for that file (see `bot_refresh_files`; the
  events protocol and the relay MAC vectors have none).

A change that does not pass fails the check unless the pull request carries
the OVERRIDE_LABEL label, which turns the failure into a visible warning: for
SDK work prepared ahead of a rollout, or a file a maintainer has confirmed by
other means.

Options:
  --api-url URL        the deployed API (default: DEFAULT_API_URL)
  --served-spec FILE   compare with this OpenAPI document instead of fetching
  --pr NUMBER          the pull request (with GITHUB_REPOSITORY and GH_TOKEN
                       set: read its current labels and the provenance of a
                       bot refresh through the `gh` CLI)
  --pr-author LOGIN, --pr-head-repo OWNER/REPO, --pr-head-ref REF,
  --pr-head-sha SHA    the pull request's author and head, from the event

Exit status: 0 passed (or overridden), 1 failed, 2 usage error.
"""

from __future__ import annotations

import argparse
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.request
from collections.abc import Callable, Iterable, Iterator
from dataclasses import dataclass, field
from typing import Any

DEFAULT_API_URL = "https://api.daytona.com"
API_CONTRACT = "contract/api-openapi.json"
OVERRIDE_LABEL = "contract-ahead-of-deploy"

# The automated contract refresh: the bot account opens one pull request per
# component from a branch of this repository, and publishes a file only once
# the deployment runs the build it was rendered from.
BOT_LOGIN = "daytonaBot"
BOT_BRANCH_FILES = {
    "bot/contract-api": API_CONTRACT,
    "bot/contract-toolbox": "contract/toolbox-openapi.json",
    "bot/contract-proxy": "contract/proxy-errors.json",
    "bot/contract-router": "contract/router-errors.json",
}

# Parts of the public contract that its renderer writes rather than copies.
IGNORED_TOP_LEVEL = frozenset({"info", "servers", "x-provenance"})
IGNORED_KEYS = frozenset({"x-daytona-open-enum", "x-daytona-exact-enum"})
# Documentation text: not held to the deployment's wording. An empty one
# documents nothing and counts as absent, so the public copy may blank one.
TEXT_KEYS = frozenset({"description", "summary"})
TEXT_TAILS = frozenset((key,) for key in TEXT_KEYS)

MAX_SPEC_BYTES = 64 * 1024 * 1024
FETCH_ATTEMPTS = 3
FETCH_TIMEOUT_SECONDS = 30
MAX_REPORTED = 40

Path = tuple[str, ...]
Fact = tuple[Path, str]


# --- comparing two OpenAPI documents ---------------------------------------


def _item_key(item: Any, index: int, parent: str) -> str:
    """A stable key for one element of a list of objects, so that facts do not
    depend on an element's position where the element names itself."""
    if isinstance(item, dict):
        if isinstance(item.get("$ref"), str):
            return f"[$ref {item['$ref']}]"
        if parent == "parameters" and isinstance(item.get("name"), str):
            return f"[{item.get('in', '')} parameter {item['name']}]"
        if parent == "tags" and isinstance(item.get("name"), str):
            return f"[tag {item['name']}]"
        if parent == "security":
            return f"[security {' + '.join(sorted(item)) or '(none)'}]"
        if parent == "servers" and isinstance(item.get("url"), str):
            return f"[server {item['url']}]"
    return f"[{index}]"


def _normalize(node: Any, parent: str = "", top: bool = True) -> Any:
    """`node` as nested dicts: lists of objects keyed by `_item_key`, lists of
    scalars (enums, `required`, `type`) as sets of members."""
    if isinstance(node, dict):
        return {
            key: _normalize(value, key, False)
            for key, value in node.items()
            if key not in IGNORED_KEYS
            and not (top and key in IGNORED_TOP_LEVEL)
            and not (key in TEXT_KEYS and value == "")
        }
    if isinstance(node, list):
        if all(not isinstance(item, (dict, list)) for item in node):
            return {f"[has {json.dumps(item)}]": True for item in node}
        out: dict[str, Any] = {}
        for index, item in enumerate(node):
            key = _item_key(item, index, parent)
            value = _normalize(item, parent, False)
            while key in out and out[key] != value:
                key += "'"
            out[key] = value
        return out
    return node


def _leaves(node: Any, path: Path = ()) -> Iterator[Fact]:
    if isinstance(node, dict):
        if not node:
            yield path, "{}"
        for key, value in node.items():
            yield from _leaves(value, (*path, key))
    else:
        yield path, json.dumps(node, sort_keys=True)


def facts(spec: Any) -> set[Fact]:
    return set(_leaves(_normalize(spec)))


def _render(path: Path) -> str:
    return " › ".join(path)


def _is_text(path: Path) -> bool:
    """A documentation string, not a property that happens to be named
    `description` (`properties › description`)."""
    return path[-1:] in TEXT_TAILS and path[-2:-1] != ("properties",)


@dataclass
class Comparison:
    missing: list[str] = field(default_factory=list)
    reworded: list[str] = field(default_factory=list)


def compare(served: Any, added: Iterable[Fact]) -> Comparison:
    """Where `served` lacks or differs from an added fact, one line each,
    reported at the first node the deployment does not have. Text on a node
    the deployment has goes to `reworded`, everything else to `missing`."""
    tree = _normalize(served)
    missing: dict[str, None] = {}
    reworded: dict[str, None] = {}
    for path, value in sorted(added):
        node = tree
        have = None
        for depth, key in enumerate(path):
            if not isinstance(node, dict) or key not in node:
                if depth == len(path) - 1 and _is_text(path):
                    have = "none"
                else:
                    missing.setdefault(f"{_render(path[: depth + 1])}: not deployed", None)
                break
            node = node[key]
        else:
            if isinstance(node, dict):
                if value == "{}":
                    continue  # an empty object or list: a subset of any
                have = "an object or list"
            else:
                have = json.dumps(node, sort_keys=True)
                if have == value:
                    continue
        if have is None:
            continue
        line = f"{_render(path)}: {value} (deployed: {have})"
        (reworded if _is_text(path) else missing).setdefault(line, None)
    return Comparison(list(missing), list(reworded))


def missing_from(served: Any, added: Iterable[Fact]) -> list[str]:
    return compare(served, added).missing


def _at(tree: Any, path: Path) -> Any:
    for key in path:
        if not isinstance(tree, dict) or key not in tree:
            return None
        tree = tree[key]
    return tree


def _dropped_requirement(path: Path, new_tree: Any) -> str | None:
    """What a fact the change removes stops requiring, when the thing it
    required stays in the contract; else None. Two forms: a member of a
    schema's `required` list whose property the schema keeps (a property
    dropped together with its entry is the public subset, not a change), and
    `required: true` on a parameter or request body that stays."""
    if path[-2:-1] == ("required",) and path[-1].startswith("[has "):
        name = json.loads(path[-1][len("[has ") : -1])
        properties = _at(new_tree, (*path[:-2], "properties"))
        if isinstance(properties, dict) and name in properties:
            return f"{_render(path[:-2])} › required: drops {json.dumps(name)}"
    # A flag set to false instead of dropped is an addition, compared like any
    # other; a property named `required` (`properties › required`) is no flag.
    if (
        path[-1:] == ("required",)
        and path[-2:-1] != ("properties",)
        and isinstance(_at(new_tree, path[:-1]), dict)
        and _at(new_tree, path) is None
    ):
        return f"{_render(path[:-1])}: no longer required"
    return None


def kept_requirement_drops(old: Any, new: Any) -> list[tuple[Path, str]]:
    """The requirements the change drops from things it keeps."""
    new_tree = _normalize(new)
    out = []
    for path, value in sorted(facts(old) - facts(new)):
        # Only `true` facts can be requirements: a `required` list member
        # (normalized to true) or a `required: true` flag.
        if value != "true":
            continue
        line = _dropped_requirement(path, new_tree)
        if line is not None:
            out.append((path, line))
    return out


def dropped_requirements(old: Any, new: Any, served: Any) -> list[str]:
    """Requirements the change drops while the deployment still has them:
    the SDK would treat a field or parameter the server needs as optional."""
    served_tree = _normalize(served)
    return [
        f"{line}, but the deployed API requires it (restore the requirement, or wait until the deployment drops it)"
        for path, line in kept_requirement_drops(old, new)
        if _at(served_tree, path) is True
    ]


# --- inputs ------------------------------------------------------------------


def git(*args: str) -> str:
    return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout


def changed_contract_files(base: str, head: str) -> list[str]:
    out = git("diff", "--name-only", "--no-renames", base, head, "--", "contract/")
    return sorted(out.splitlines())


def load_at(rev: str, path: str, absent: Any = None) -> Any:
    """The JSON document at `rev:path`, or `absent` when the file does not exist there."""
    if subprocess.run(["git", "cat-file", "-e", f"{rev}:{path}"], check=False, capture_output=True).returncode != 0:
        return absent
    return json.loads(git("show", f"{rev}:{path}"))


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args: Any, **kwargs: Any) -> None:
        return None


class FetchError(Exception):
    pass


def fetch_served_spec(api_url: str, sleep: Callable[[float], None] = time.sleep) -> Any:
    """The OpenAPI document the deployment publishes. Unauthenticated: the
    document is public. Redirects are not followed."""
    if not api_url.startswith("https://"):
        raise FetchError(f"the API URL must be https: {api_url}")
    url = api_url.rstrip("/") + "/openapi.json"
    opener = urllib.request.build_opener(_NoRedirect)
    request = urllib.request.Request(url, headers={"Accept": "application/json"})
    last = "no attempt"
    for attempt in range(FETCH_ATTEMPTS):
        if attempt:
            sleep(5 * attempt)
        try:
            with opener.open(request, timeout=FETCH_TIMEOUT_SECONDS) as response:
                body = response.read(MAX_SPEC_BYTES + 1)
        except urllib.error.HTTPError as error:
            last = f"HTTP {error.code}"
            if error.code < 500 and error.code != 429:
                break
            continue
        except (urllib.error.URLError, TimeoutError, OSError) as error:
            last = str(getattr(error, "reason", error))
            continue
        if len(body) > MAX_SPEC_BYTES:
            raise FetchError(f"{url} is larger than {MAX_SPEC_BYTES} bytes")
        try:
            spec = json.loads(body)
        except ValueError as error:
            raise FetchError(f"{url} is not JSON: {error}") from None
        if not isinstance(spec, dict) or not isinstance(spec.get("paths"), dict):
            raise FetchError(f"{url} is not an OpenAPI document")
        return spec
    raise FetchError(f"could not read {url}: {last}")


@dataclass
class PullRequest:
    number: str
    author: str
    head_repo: str
    head_ref: str
    head_sha: str
    repo: str
    gh: Callable[[str], Any]
    _labels: list[str] | None = field(default=None, init=False)

    def labels(self) -> list[str]:
        """The labels it carries now (not those of the event that started the
        run, which a re-run would replay)."""
        if self._labels is None:
            found = self.gh(f"repos/{self.repo}/issues/{self.number}/labels?per_page=100")
            self._labels = [label["name"] for label in found]
        return self._labels

    def commit_logins(self, sha: str) -> tuple[str, str]:
        """GitHub logins of a commit's author and committer ("" for an email
        no account owns)."""
        commit = self.gh(f"repos/{self.repo}/commits/{sha}")
        return ((commit.get("author") or {}).get("login", ""), (commit.get("committer") or {}).get("login", ""))


class GitHubError(Exception):
    pass


class HistoryError(Exception):
    pass


def commits_touching(base: str, head: str, path: str) -> list[str]:
    """The commits after `base` up to `head` that change `path`. Needs the
    whole history between them: a shallow clone would hide older commits."""
    if git("rev-parse", "--is-shallow-repository").strip() == "true":
        raise HistoryError("the checkout is shallow; the bot refresh check needs the pull request's whole history")
    return git("log", "--format=%H", f"{base}..{head}", "--", path).split()


def gh_api(endpoint: str) -> Any:
    done = subprocess.run(["gh", "api", endpoint], check=False, capture_output=True, text=True)
    if done.returncode != 0:
        raise GitHubError(f"gh api {endpoint.partition('?')[0]} failed: {done.stderr.strip()}")
    return json.loads(done.stdout)


def bot_refresh_files(pr: PullRequest, base: str) -> set[str]:
    """The contract file this pull request carries as the automated refresh:
    opened by the bot account, from its branch in this repository, with
    every commit that changes the file and is not on `base` (in CI the base
    branch's tip, so commits merged in from it do not count) made by the
    bot. A fork cannot open a pull request as the bot, and a person's
    commit to the file on the bot branch, earlier or later than the bot's,
    takes it out (a maintainer who wants it in anyway adds OVERRIDE_LABEL). The commit
    check reads GitHub's mapping of the commit's email to an account, so
    someone with push access could commit under the bot's address; they
    could add the label just as well, so it guards against mistakes, not
    against them."""
    path = BOT_BRANCH_FILES.get(pr.head_ref)
    if pr.author != BOT_LOGIN or pr.head_repo != pr.repo or path is None:
        return set()
    commits = commits_touching(base, pr.head_sha, path)
    # No commit at all cannot be a refresh (and `all` of nothing is true).
    if not commits or any(pr.commit_logins(sha) != (BOT_LOGIN, BOT_LOGIN) for sha in commits):
        return set()
    return {path}


# --- the check -----------------------------------------------------------------


@dataclass
class Outcome:
    passed: list[str] = field(default_factory=list)
    notices: list[str] = field(default_factory=list)
    # Not served yet: a re-run passes once the deployment catches up.
    undeployed: list[str] = field(default_factory=list)
    # Nothing to verify against: only the bot refresh or the label passes.
    unverifiable: list[str] = field(default_factory=list)

    @property
    def failed(self) -> list[str]:
        return self.undeployed + self.unverifiable


def _bulleted(lines: list[str]) -> str:
    shown = "\n".join(f"  - {line}" for line in lines[:MAX_REPORTED])
    more = f"\n  … and {len(lines) - MAX_REPORTED} more" if len(lines) > MAX_REPORTED else ""
    return shown + more


def check(
    base: str,
    head: str,
    served: Callable[[], Any],
    bot_files: Callable[[str], set[str]],
) -> Outcome:
    outcome = Outcome()
    base = git("merge-base", base, head).strip()
    for path in changed_contract_files(base, head):
        if path == API_CONTRACT:
            new = load_at(head, path)
            if new is None:
                outcome.unverifiable.append(f"{path}: deleted")
                continue
            old = load_at(base, path, absent={})  # a new file: everything in it is an addition
            added = facts(new) - facts(old)
            drops_required = bool(kept_requirement_drops(old, new))
            if not added and not drops_required:
                outcome.passed.append(f"{path}: adds nothing the deployment could lack")
                continue
            try:
                spec = served()
            except FetchError as error:
                outcome.undeployed.append(f"{path}: {error}; re-run this check later")
                continue
            result = compare(spec, added)
            missing = result.missing + dropped_requirements(old, new, spec)
            if result.reworded:
                outcome.notices.append(
                    f"{path}: {len(result.reworded)} text(s) worded differently from the deployment "
                    f"(not a failure: the deployment rewords its documentation):\n{_bulleted(result.reworded)}"
                )
            if missing:
                outcome.undeployed.append(
                    f"{path}: {len(missing)} change(s) the deployed API does not serve:\n{_bulleted(missing)}"
                )
                continue
            version = spec.get("info", {}).get("version", "unknown")
            outcome.passed.append(f"{path}: every addition is deployed (API version {version})")
        elif path in bot_files(base):
            outcome.passed.append(f"{path}: the automated contract refresh, published once deployed")
        else:
            outcome.unverifiable.append(f"{path}: changed by hand")
    return outcome


def _annotate(level: str, text: str) -> str:
    return f"::{level}::" + text.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


UNDEPLOYED_NOTE = (
    "Contract files carry what the deployed API serves. Re-run this check once the change is deployed; "
    "where the deployment already serves it differently (`deployed: …`), update the contract to match. "
    f"For SDK work prepared ahead of a rollout, a maintainer can add the `{OVERRIDE_LABEL}` label to "
    "merge it anyway."
)
UNVERIFIABLE_NOTE = (
    "The deployment publishes no document to check these files against, so re-running does not help: "
    "they pass only as the automated contract refresh of that file (the sandbox events protocol and "
    f"the relay MAC vectors have none), or with the `{OVERRIDE_LABEL}` label once a maintainer has confirmed the change is deployed "
    "or is fine to merge ahead of it."
)
OVERRIDE_NOTE = (
    f"The `{OVERRIDE_LABEL}` label is set: these contract changes are merged without the deployment confirming them."
)


def report(outcome: Outcome, overridden: bool, summary_path: str | None) -> int:
    for line in outcome.passed:
        print(f"ok: {line}")
    for line in outcome.notices:
        print(_annotate("notice", line))
    lines = ["## Contract deployed", ""]
    lines += [f"- ✅ {line}" for line in outcome.passed]
    lines += ["- ℹ️ " + line.replace("\n", "\n  ") for line in outcome.notices]
    if not outcome.failed:
        print("The contract change matches the deployed API.")
        status = 0
    else:
        level = "warning" if overridden else "error"
        for line in outcome.failed:
            print(_annotate(level, line))
        lines += [f"- {'⚠️' if overridden else '❌'} " + line.replace("\n", "\n  ") for line in outcome.failed]
        if overridden:
            notes = [OVERRIDE_NOTE]
            print(_annotate("warning", OVERRIDE_NOTE))
            status = 0
        else:
            notes = ([UNDEPLOYED_NOTE] if outcome.undeployed else []) + (
                [UNVERIFIABLE_NOTE] if outcome.unverifiable else []
            )
            for note in notes:
                print(note)
            status = 1
        lines += ["", *notes]
    if summary_path:
        with open(summary_path, "a", encoding="utf-8") as summary:
            summary.write("\n".join(lines) + "\n")
    return status


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--base", required=True)
    parser.add_argument("--head", required=True)
    parser.add_argument("--api-url", default=DEFAULT_API_URL)
    parser.add_argument("--served-spec")
    parser.add_argument("--pr")
    parser.add_argument("--pr-author", default="")
    parser.add_argument("--pr-head-repo", default="")
    parser.add_argument("--pr-head-ref", default="")
    parser.add_argument("--pr-head-sha", default="")
    args = parser.parse_args(argv)

    bot_cache: list[set[str]] = []

    def served() -> Any:
        # Called at most once: for the one API contract file.
        if args.served_spec:
            with open(args.served_spec, encoding="utf-8") as spec_file:
                return json.load(spec_file)
        return fetch_served_spec(args.api_url)

    pr = None
    if args.pr:
        repo = os.environ.get("GITHUB_REPOSITORY", "")
        if not repo:
            parser.error("--pr needs GITHUB_REPOSITORY")
        pr = PullRequest(args.pr, args.pr_author, args.pr_head_repo, args.pr_head_ref, args.pr_head_sha, repo, gh_api)

    def bot_files(base: str) -> set[str]:
        # Asked once per changed file other than the API contract; read once.
        if not bot_cache:
            bot_cache.append(bot_refresh_files(pr, base) if pr else set())
        return bot_cache[0]

    try:
        outcome = check(args.base, args.head, served, bot_files)
        overridden = bool(outcome.failed) and pr is not None and OVERRIDE_LABEL in pr.labels()
    except GitHubError as error:
        print(_annotate("error", f"{error}; re-run this check"))
        return 1
    except HistoryError as error:
        print(_annotate("error", f"{error}; check out the full history (fetch-depth: 0)"))
        return 1
    return report(outcome, overridden, os.environ.get("GITHUB_STEP_SUMMARY"))


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
