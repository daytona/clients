**Python `websockets` floor raised to 14.1** — the Python SDK now requires
`websockets>=14.1` (was `>=13`). Earlier releases drop the messages their
asyncio client has buffered when the server's close frame arrives, so a PTY
connection would lose the last output a terminal wrote before it ended. 14.1
supports every Python the SDK supports.
