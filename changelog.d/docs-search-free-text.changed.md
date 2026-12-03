**Sandbox search query text** — the Python, TypeScript and Go search
references, the READMEs and `daytona sandbox search --help` say what `q`
matches: a sandbox matches when any word of `q` is a whole word of its name or
image reference (no prefix matching; the prefix filters cover that), a `q`
shaped like a sandbox id also matches that sandbox, and results follow the sort
(newest first by default), never relevance. The Python and TypeScript
references also say that an empty `states`, `sandbox_class` / `sandboxClass`
or `region` list, or empty `labels`, is refused rather than read as no filter.
