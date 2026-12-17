**CLI: `sandbox usage` deprecated** — the API has retired the sandbox usage
endpoint and answers it with `410 GONE`, whose message names the analytics
API routes that return a sandbox's resource readings and billed usage.
`daytona sandbox usage <id>` now prints a deprecation notice and exits with
that error; the command is removed in 3.0.
