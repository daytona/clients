**Interpreter first-run docs** — Python, TypeScript and Go: `run_code()` /
`runCode()` / `RunCode` and the READMEs say that the first run of a language
needs no network access, because the platform provides `ipykernel` and Deno in
Linux sandboxes. They list what remains for the image: Python for Python code,
`deno` for TypeScript and JavaScript on a musl-based image such as Alpine, and
access to PyPI for a Python other than CPython 3.9 to 3.14 (3.11 to 3.13 on
musl). `KernelUnavailableError` / `ErrKernelUnavailable` stays the error for a
kernel that cannot be installed or started.
