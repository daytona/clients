**Interpreter first-run docs** — Python, TypeScript and Go: `run_code()` /
`runCode()` / `RunCode` and the READMEs say that in a Linux sandbox (GPU
sandboxes included) the first run of a language needs no network access,
because the platform provides `ipykernel` and Deno. They list what remains for
the image: Python for Python code; a `deno` built for musl on the image's
`PATH` for TypeScript and JavaScript on a musl-based image such as Alpine,
because the platform's Deno needs glibc; and access to PyPI for a Python the
platform's `ipykernel` does not cover, which is any Python other than CPython
3.9 to 3.14 on glibc or 3.11 to 3.13 on musl, a free-threaded build, and a
Python on an image with glibc older than 2.26. A macOS sandbox still installs
`ipykernel` from PyPI and Deno from `dl.deno.land` on the first run, so a
network policy there must allow those hosts unless the image's Python has
`ipykernel` and its `venv` module and `deno` is on the image's `PATH`.
`KernelUnavailableError` / `ErrKernelUnavailable` stays the error for a kernel
that cannot be installed or started.
