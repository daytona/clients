# 0007. The Daytona MCP and Sandbox MCP

Status: accepted

## Context

An agent with a shell can use the CLI. An MCP client without a shell needs
tools it can call directly; code assigning one sandbox to an agent also
needs a credential narrower than a project API key. These are different
scopes, but commands, processes and files must behave alike in both.

## Decision

### Two servers, with one implementation of the sandbox tools

The **Daytona MCP** acts on a project. The recommended connection is hosted
at `https://mcp.daytona.com/mcp`, using OAuth or a project API key as a
bearer. The same CLI binary provides local stdio (`daytona mcp`, using the
CLI's credentials) and self-hosted Streamable HTTP (`daytona mcp serve`,
using each request's bearer, never the local sign-in).

The **Sandbox MCP** acts on one sandbox, at its toolbox base URL plus
`/mcp`. It accepts only a sandbox access token. Its operations narrow which
tools are listed and callable: `toolbox:exec` grants command and process
tools, `toolbox:fs` grants file tools. It has no project lifecycle, API or
link tools. A sandbox token cannot mint another credential.

Both servers build in the same eight tools from package `sandboxtools` in
the Apache-2.0 module `github.com/daytona/clients/mcp/v2`, under `mcp/`:

- `sandbox_exec`, `sandbox_process_list`, `sandbox_process_logs`,
  `sandbox_process_kill`;
- `sandbox_read_file`, `sandbox_write_file`, `sandbox_edit_file`,
  `sandbox_list_files`.

Definitions, validation, limits, result handling and sandbox instructions
live in that module, not in the guest. The Daytona MCP executes those tools
against ordinary toolbox routes; it does not relay them through the Sandbox
MCP. Its tools therefore do not require the region to serve the Sandbox MCP.
Each server builds its own pinned module version; a tool fix reaches it
when that server upgrades.

The project-wide Daytona MCP adds a `sandbox` input to each sandbox tool,
plus create, list, delete, three link tools and the API tools. Read-only
operations have separate tools and read-only annotations. Long commands
return a process ID to continue reading rather than being killed when a
call's wait ends. Results are bounded so logs cannot fill the conversation.

### API writes are an explicit connection choice

`daytona_api_search` discovers workload operations and their schemas;
`daytona_api_read` executes reads. Only `?api_writes=1` over HTTP or
`--api-writes` over stdio lists `daytona_api_write`. The write tool always
has a destructive annotation, so approval remembered for the read tool
never becomes approval to write.

`?api=0` over HTTP or `--no-api` over stdio lists neither API tool, and
leaves out the paragraph of the instructions about them, for clients that
should see only the dedicated tools. It cannot be combined with API writes
or one-sandbox mode. Both tools stay listed by default: within 2.x a tool is
not removed from a connection.

The toggle does not disable ordinary sandbox writes such as execution,
file edits, creation or deletion. It prevents model mistakes, not a
malicious client using the permissions its credential already grants.
Credential-minting, secret-value and Mac-reservation-buying API operations
are not callable through the API tools; a macOS sandbox that runs or is
paused on a reservation with auto-renew on keeps that reservation renewing.
Credential fields in results are redacted.
Tool annotations inform a client's approval policy; they do not enforce it.

### One-sandbox mode without printing a token

`daytona mcp --sandbox ID` and the hosted URL's `?sandbox=ID` offer the eight
sandbox tools without a `sandbox` input, plus preview, upload and download
link tools. Project lifecycle and API tools are absent. The connection
refreshes sandbox credentials itself and prints none.

This limits the model's tool surface, not the client's credential. A client
holding the OAuth token can reconnect without the sandbox selector. Code
that must be confined to one sandbox uses the Sandbox MCP with a sandbox
token instead. The SDKs' endpoint helpers return its URL, bearer header,
expiry and recommended client timeout. There is deliberately no
`daytona mcp endpoint` command: printing that bearer would expose a token
in terminal output and logs when a person can use one-sandbox mode instead.

### Stability and releases

Tool names, input fields and annotations are stable within 2.x; the one
annotation change allowed is `destructiveHint` or `openWorldHint` turning
from `false` to `true`, which can only make a client more careful. Outputs
may gain fields and new tools may appear. The shared tools' golden
`tools/list` contract also records error codes; descriptions can improve
without changing the contract. See [VERSIONING.md](../VERSIONING.md#the-mcp-servers).

The module is tagged `mcp/vX.Y.Z[-pre.N]` at the CLI release's source commit
with every CLI release that contains it, following `publish_cli`, not
`publish_go`. Its Go API has no compatibility promise: server consumers
pin exact versions. The tool contract, rather than Go signatures, is the
stable interface.

### Migration and exclusions

`daytona mcp start` remains a deprecated stdio alias and emits its notice
only on stderr. The old `mcp init` and `mcp config` commands fail with
one-line setup guidance; 2.x neither writes client configuration files nor
prints the old generated configuration.

There are no computer-use or stateful interpreter tools, no tool per CLI
command, and no gateway for third-party MCP servers inside a sandbox.

## Alternatives

- **One server whose credential changes its scope:** makes the same URL
  behave as two products and couples project access to sandbox routing.
- **Separate sandbox-tool implementations:** definitions and behavior drift.
- **Put the shared tools in the CLI or Go SDK:** the CLI's internal,
  AGPL-3.0 packages cannot serve as the public Apache-2.0 module; SDK users
  should not acquire an MCP dependency for ordinary SDK calls.
- **One API-call tool whose annotation changes:** a remembered read approval
  could authorize writes after changing a setting.
- **Always enable API writes:** exploration should not expose the general
  API write surface unless the connection requests it.
- **Edit client configuration files:** formats change independently of CLI
  releases; clients own installation and configuration.

## Consequences

- Most people connect to the Daytona MCP; frameworks delegating one sandbox
  use a sandbox token and the Sandbox MCP.
- The CLI carries the tools from its own source commit. A separately
  upgraded Sandbox MCP may temporarily have different descriptions.
- Organization regions work wherever the caller can reach their proxy.
  Private proxies require local or self-hosted use with an explicit private
  dial range; keeping sandbox data inside that network requires running the
  server there rather than using the hosted service.
- API, API-write and one-sandbox selectors are usability controls, not
  authorization boundaries. Approval policy remains the client's job.
- New output fields and tools must be safe for existing clients to ignore.
