**Build-then-create wait budget** — In Python, TypeScript and Go, an explicit
positive create timeout now covers the image's wait for a builder plus the
sandbox's wait for capacity, excluding the build's run time. Omitted or `-1`
keeps the server default or maximum for the sandbox step only.
For a bare registry import, only the build timeout bounds the image wait;
the full create timeout applies to the sandbox step.
