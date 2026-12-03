**Go: waits on many sandboxes no longer cost a scan of every subscription per
stream frame** — the sandbox events stream's loop looked through every
watched sandbox on each incoming frame to find refused subscriptions due for
a retry, so with tens of thousands of waits it spent most of a CPU core under
a lock and noticed state changes late. It now looks only when a retry is due.
