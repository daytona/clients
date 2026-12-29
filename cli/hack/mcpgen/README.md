# Workload API index

Run from `cli/`:

```sh
go run ./hack/mcpgen -contract ../contract/api-openapi.json -out gen/mcp/apiindex
go test ./hack/mcpgen ./gen/mcp/apiindex
```

`hack/gen.sh` runs this step automatically. The generator uses only the Go
standard library (and the CLI's own `internal/mcp/credname`) and never
fetches remote references. Inputs are capped at
32 MiB. Output has no timestamps, absolute paths, or machine-dependent data.
The generated Go model, JSON catalog, runtime and review-queue test all come
from this directory; do not edit generated files.

## Review policy

`classification.json` is the reviewed allowlist for writes and the redaction
policy for response properties. Reads are GET operations. Only operations
whose security permits a single `api_key` or `platform_token` bearer qualify.
An operation requiring an additional authentication scheme does not qualify.
Explicit exclusions carry the refusal that the API tools return.

Every newly published write needs a deliberate `create`, `fork`, or `write`
decision. `create` requires the sandbox lifetime/idle defaults at execution.
`fork` preserves its source's lifecycle policy. Other writes, including the
migration import, do not create a fresh sandbox without existing policy.
Both future GPU creates are reviewed as `create` even before publication.
Purchases, credentials, secret setters, binary uploads and dedicated-tool
operations are explicitly excluded.

Response property review keys retain their component schema names, such as
`SandboxCreateOperation.access_token`. Inline children extend the property
path; arrays and composition preserve that path. A reference starts a new
component name. All response statuses are traversed.

Reviewed keeps in the current contract:

| Properties | Reason |
|---|---|
| `Sandbox.toolbox_proxy_url`, `SandboxCreateOperation.toolbox_proxy_url`, `ForkSandboxOperation.toolbox_proxy_url`, `Region.api_base_url` | Base addresses contain no bearer credential. |
| `SandboxPort.url` | Plain private-port address; access still requires a separate credential. |
| `OutboundProxy.url` | A forward proxy's address in normalized `<scheme>://<host>:<port>` form; its credentials live in a secret. |
| `ProjectApiKey.key_prefix`, `ProjectApiKey.key_suffix` | Deliberately public recognition fragments, not the complete key. |
| `OrganizationLimits.api_keys_per_organization`, `.api_keys_per_project`, `.secrets_per_project` | Numeric limits/usage, not credential values. |
| `SandboxCreateOperation.access_token_expires_at` | Expiration timestamp only. |
| `SandboxSecrets.secrets`, `SecretPage.secrets`, `SecretSearchPage.secrets`, `V0SandboxImport.secret_env_vars`, `OutboundProxy.credentials_secret` | Secret names, metadata or environment-variable names; never values. |
| `Sandbox.ca_certificate_fingerprints` | SHA-256 fingerprints of the configured CA certificates (public or private roots); never key material. |
| `SandboxIdentity.identity_tokens` | Identity token bindings: environment-variable name, header and prefix, audience, allowed domains, algorithm, claim labels and lifetime; never a minted token. |
| `SandboxIdentityBinding.aws_session_tags`, `SandboxIdentityFetch.aws_session_tags`, `SandboxIdentityAwsSessionTags.transitive_tag_keys` | AWS session tag settings: claim label names; never a minted token or an AWS credential. |
| `V0MigrationSummary.api_keys` | Count of keys, not key material. |

`SandboxCreateOperation.access_token` is redacted. `BuildLogsUrl.url` is
redacted conservatively because a returned log link can carry authorization.
`format: password` and `writeOnly: true` always force redaction, even if a
property is reviewed as `keep`.

A response property is sensitive when its name may hold a credential, by
the list in `cli/internal/mcp/credname`, or when it is marked
`format: password` or `writeOnly`. The API tools' response filter redacts
free-form map keys with the same list, so the two cannot disagree.
An unknown sensitive property is redacted and named in `unclassified.txt`.
An unknown write, unsupported required header/cookie, or body without an
`application/json` media type is omitted and named there. A GET that requires
`Idempotency-Key` needs review: a fresh key cannot identify an earlier request.
Generation succeeds, so a contract refresh can
produce a reviewable change; the generated Go test requires the queue to
be empty. Missing/unsupported schema references close the affected subtree
and enter the queue. Cycles and excessive depth close the subtree as an
opaque schema, redacted in responses; never an open schema.

## Runtime metadata

`apiindex.Operations` and `apiindex.Lookup` return owned snapshots; callers
cannot mutate the shared index. `apiindex.Refusal` describes exclusions.

The model's JSON tags use snake_case: this is an internal index, not a JSON
Schema document. Search presentation converts `additional_properties`,
`any_of`, `one_of` and `all_of` to standard JSON Schema names. Internal
`write_only` and redaction flags guide filtering and are intentionally omitted.
Header metadata preserves wire names; search presents required `If-Match`
as `if_match` without changing the execution metadata.

Numeric, string, array and object bounds, defaults and read-only annotations
are retained, including at the request depth cutoff. Exclusive bounds retain
their JSON boolean or numeric representation. A reference's sibling bounds
are conjunctive through `AllOf`, never overrides that weaken the target.
`OpenEnum` preserves `x-daytona-open-enum`: `Enum` lists known examples rather
than restricting values when this flag is true. Closed enums keep `Enum`
without the flag. Presentation must use standard JSON Schema names.

Request/parameter schemas stop at depth four and descriptions stop at 160
Unicode characters. Response schemas retain full descriptions and resolved
descendants for filtering at every depth. Cyclic/excessively deep branches
are opaque, and redacted in responses. Objects with declared properties are
closed to unknown response fields unless `additionalProperties` explicitly
opens them. An object-typed schema without properties and a free-form map
have `Open: true`; a schema without a type does not. Consumers must still
redact sensitive dynamic keys and filter typed map values.
