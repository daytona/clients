**`.v0`: session, command and PTY ids are single path segments** — with the
0.241.0 bundle, TypeScript's `.v0` sends each session, command and PTY id as
exactly one percent-encoded path segment when it streams command logs or
connects to a PTY, and its process calls refuse an empty or whitespace-only
id, `.`, `..` and an id holding an unpaired surrogate before any request.
Every other id made of letters, digits, `-`, `.`, `_` and `~` (`a.b`, for
example) produces the same requests as before.
