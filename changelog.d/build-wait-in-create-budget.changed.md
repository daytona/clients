**Build-then-create wait budget** — In Python, TypeScript and Go, an explicit
positive create timeout now covers the image's wait for a builder plus the
sandbox's wait for capacity, excluding the build's run time. Omitted or `-1`
keeps the server default or maximum for the sandbox step only.
Bare registry imports keep the full sandbox create timeout because their pull
and conversion time cannot be separated from queue time.
