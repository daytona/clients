**`daytona upgrade`** — runs the SDK migration tool that matches the project
(`npx @daytona/upgrade` for TypeScript and JavaScript, `uvx daytona-upgrade`
for Python, or both in turn), the newest tool release at or below the CLI's
version, passing every argument through unchanged and its exit status back;
`--dry` also prints each command. It needs `npx` or `uvx` on `PATH`, reads no
CLI configuration or credential, and refuses the CLI's global flags other than
`--yes`.
