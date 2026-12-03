**TypeScript PTY connections report abnormal closes** — a PTY connection's
`readable` now throws `ConnectionError` (naming the close status and reason)
when the sandbox closes it with an error status (1008 for a refused or expired
cursor or a slow reader, 1011) or the connection drops (1006), instead of
ending as if the terminal had exited. A `for await` loop over `readable` that
used to end in these cases now throws: catch `ConnectionError` to tell a lost
connection from the terminal's end. A normal close, and the caller's own
`close()`, still end the loop normally. Go already reported these as
`ErrConnection`.
