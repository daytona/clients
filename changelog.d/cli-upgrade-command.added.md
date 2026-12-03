**`daytona upgrade`** — runs the SDK migration tool that matches the project
(`npx @daytona/upgrade` for TypeScript and JavaScript, `uvx daytona-upgrade`
for Python, or both in turn): the newest tool release of the CLI's major at or
below its version (for a pre-release CLI, the newest pre-release of its own
version), passing every argument through unchanged and its exit status back;
`--dry` also prints each command, and `--yes` also stops `npx` from asking
before it installs the tool. It needs `npx` or `uvx` on `PATH`, reads no
CLI configuration or credential, and refuses the CLI's global flags other than
`--yes`.
