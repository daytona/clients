**Go PTY connections end with `io.EOF`** — in the Go SDK, `PTYConnection.Read`
now returns `io.EOF` when a terminal ends normally, as documented. The sandbox
closes a terminal's connection without a close status, which `Read` reported
as an `ErrConnection` error before; callers that treated that error as the
end of the terminal now get `io.EOF`.
