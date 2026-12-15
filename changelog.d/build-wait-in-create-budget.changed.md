**Build-then-create wait budget** — For Dockerfile builds in Python, TypeScript
and Go, an explicit positive create timeout now covers the image's wait for a
builder plus the sandbox's wait for capacity, excluding the build's reported
run time (with no last build reported, the whole image wait counts).
Spending that budget while the image is pending, or finding less than one
second left when it is ready, raises `ImageBuildTimeoutError` with the image id
and creates no sandbox. Omitted or `-1`
keeps the server default or maximum for the sandbox step only.
For a bare registry import, only the build timeout bounds the image wait;
the full create timeout applies to the sandbox step.
An explicit zero create timeout is rejected before build submission in every SDK.
