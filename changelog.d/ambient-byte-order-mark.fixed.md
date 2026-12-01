**Byte order marks in environment variables** — the Python, TypeScript and Go
SDKs now trim the same characters from both ends of every `DAYTONA_*`
environment variable: whitespace and a byte order mark (U+FEFF). A
`DAYTONA_API_KEY` or `DAYTONA_JWT_TOKEN` written by an editor that adds a byte
order mark now works in Python and Go as it did in TypeScript, and TypeScript no
longer differs from the other two on the few separator characters its own trim
handled differently. Explicit credentials are unchanged: only surrounding
spaces, tabs and line breaks are trimmed from them.
