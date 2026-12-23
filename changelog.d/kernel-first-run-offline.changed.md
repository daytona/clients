**Interpreter first-run docs** — Python, TypeScript and Go: `run_code()` /
`runCode()` / `RunCode` and the READMEs say that in a Linux sandbox (GPU
sandboxes included) the first run of a language needs no network access,
because the platform provides `ipykernel` and Deno. They list what remains for
the image: Python for Python code, `deno` for TypeScript and JavaScript on a
musl-based image such as Alpine, and access to PyPI for a Python the platform's
`ipykernel` does not cover (other than CPython 3.9 to 3.14, or 3.11 to 3.13 on
musl; free-threaded builds and images with glibc older than 2.26). A macOS
sandbox still installs `ipykernel` from PyPI and Deno from `dl.deno.land` on
the first run unless its image ships them, so a network policy there must
allow those hosts. `KernelUnavailableError` / `ErrKernelUnavailable` stays the
error for a kernel that cannot be installed or started.
