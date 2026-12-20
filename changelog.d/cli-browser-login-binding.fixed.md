**CLI: browser login completes only in the browser it opened** — `daytona
login` now opens (and prints) a one-time sign-in link on `127.0.0.1` that
sends the browser on to the identity provider, instead of the provider's
authorization URL, and accepts the sign-in response only from the browser
that opened that link first. A response from any other browser is refused,
and the login stops without saving anything when the link is also opened in
a second browser before the CLI saves the sign-in. On Linux, requests to the
login's port from another user's processes, over IPv4 or IPv6, are refused,
and so are requests whose owner cannot be determined from the readable socket
tables; requests relayed by root on loopback (WSL 2's default forwarding,
container port proxies) and, for `sudo daytona login`, the invoking user's
browser are accepted.
