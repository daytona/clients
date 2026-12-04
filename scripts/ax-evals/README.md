# AX evals

Each surface declares its own `tasks` in `evals.json`. Python, TypeScript, CLI
and Go retain their original five tasks. `mcp` runs ten tasks; `mcp-sandbox`
runs repository tests, file editing, long-build recovery and background process
management only.

## MCP setup

The trusted harness embeds the launcher and Claude Code configuration helpers
in the stored Firegoat setup command. The shared preamble clones the exact
commit selected by the workflow; the existing CLI setup builds its `daytona`
binary. Only that binary comes from the checkout under test.

Both MCP surfaces configure Claude Code in the project the agent starts in
(`/app`): `.mcp.json` runs `/opt/daytona-mcp/launch.sh`, and
`ENABLE_TOOL_SEARCH=false` in `.claude/settings.json` loads all tools upfront
without a search tool. Claude Code's managed settings
(`/etc/claude-code/managed-settings.json`) approve the server and permit its
tools, which a project file cannot do for a `claude -p` or SDK session, and
hold a `PreToolUse` hook, which no other settings file can switch off. In the
evaluated agent's session the hook rejects **every** tool name outside
`mcp__daytona__*`: built-in shell, file, network and delegation tools, future
built-ins and other MCP servers (only `WaitForMcpServers`, which waits for the
server to connect, passes).

Firegoat grades the run with another Claude Code session in the same project,
with the same credentials, which must keep its own tools and must not start
fixtures. The hook restricts only the first session in the environment to call
a tool, the agent's, which it records atomically (`agent-session` beside the
hook); every later session keeps its tools and only reads the record (the
grading session runs as another user, which cannot write there). The launcher
serves only the session the harness launches the agent as:
`setup/mcp-agent.cjs` compares the session's `CLAUDE_CONFIG_DIR` with the one
`/app/.acpxrc.json` gives the agent. Both fail closed: a hook that cannot
record the session blocks, and without a usable launch file no session gets
the server, so the run fails visibly. An agent that calls no tool leaves the grading session first,
which the hook then blocks: such a run ends without a score. No deny rules are
written, since every session in the project would read them. These settings
are for the disposable eval environment, not a developer's machine.

Firegoat setup cannot read prompt credentials: it runs before the agent's
environment is installed. The launcher therefore provisions its fixture on
connection, before starting the MCP server. One-sandbox mode creates a sandbox
with a bounded 30-minute lifetime and launches `daytona mcp --sandbox ID`.
The CSV task instead uploads its input fixture before starting project mode.
The launcher deletes its fixture on disconnect, including a nonzero server
exit; the lifetime is the backstop if the entire eval environment disappears.
Neither diagnostics nor fixture setup output is written to protocol stdout.

The long-build task sets Claude Code's documented per-server `timeout=10000`
and `MCP_TOOL_TIMEOUT=10000` (milliseconds). The server setting takes
precedence over ambient timeout configuration. Its three builds sleep for 75
seconds: a one-second wait hands off the first; real client cancellations
interrupt the next two calls with `wait_seconds=120`. The task recovers one
while running and the other after a separate 90-second timer, checking a
ledger to detect accidental reruns. `MCP_TIMEOUT=420000` separately allows
fixture provisioning during server startup, which waits up to five minutes for
the CSV task's sandbox.
See [Claude Code MCP settings](https://code.claude.com/docs/en/mcp) and
[environment variables](https://code.claude.com/docs/en/env-vars).

## Provisioning and verification

No prompt IDs are invented. Label runs and manual `evals=all` runs skip evals
without stored Firegoat IDs with a notice, leaving provisioned surfaces runnable.
Explicit manual selections by eval, task or surface fail if an ID is missing.
The automatic sync likewise skips unprovisioned evals when no `DAYTONA_API_KEY`
is available; `sync.py --only ...` fails instead. Before enabling new surfaces, an authorized
maintainer must run `sync.py --only mcp,mcp-sandbox` with `EVALS_API_KEY` and
`DAYTONA_API_KEY`, then commit the fourteen IDs it writes into `evals.json`.
Creating these prompts writes to Firegoat; a dry run does not.
The key needs sandbox, image import and image-read permissions for the tasks.

Label runs use the workflow and definitions on `main`, not the PR's versions.
Merge the harness definitions first and allow `ax_evals_config.yaml` to sync
them before evaluating a companion implementation PR. Actual tool discovery,
client cancellation and lifetime reaping still need live evals; unit tests do
not stand in for those runs. Require two consecutive passing runs per task
before treating tool descriptions as validated.

```sh
node --test scripts/ax-evals/*.test.js
python3 scripts/ax-evals/sync.py --dry-run > /dev/null
bash scripts/ax-evals/setup/go_test.sh
```
