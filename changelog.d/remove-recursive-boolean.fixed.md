**`fs.remove(recursive=…)` is checked locally** — a `recursive` that is not a
boolean (`"yes"`, `1`) is now a `BadRequestError` before any request instead of
being sent to the sandbox, which refused it; `None` / `null` still omits it.
Python and TypeScript.
