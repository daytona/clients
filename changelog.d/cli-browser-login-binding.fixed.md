**CLI: browser login completes only in the browser it opened** — `daytona
login` now opens (and prints) a one-time sign-in link on `127.0.0.1` that
sends the browser on to the identity provider, instead of the provider's
authorization URL, and accepts the sign-in response only from the browser
that opened that link first. A response from any other browser is refused,
and the login stops with an error when the link is opened in a second
browser. On Linux, requests from another user's processes to the login's
port are refused (root-owned loopback relays, such as WSL 2's, are
accepted).
