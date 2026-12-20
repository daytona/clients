**CLI: browser login completes only in the browser it opened** — `daytona
login` now opens (and prints) a one-time sign-in link on `127.0.0.1` that
sends the browser on to the identity provider, instead of the provider's
authorization URL, and accepts the sign-in response only from the browser
that received that link's response first. A response from any other browser
is refused, and the login stops without saving anything when the link is
also opened in a second browser before the CLI saves the sign-in. On Linux,
requests to the login's port that the system's socket tables list as another
user's (over IPv4 or IPv6) are refused, and so are requests that cannot be
checked because the tables cannot be read at that moment; requests relayed
by root on loopback (WSL 2, container port proxies), for `sudo daytona
login` the invoking user's browser, and requests whose owner the tables do
not list (such as WSL 2's mirrored networking) are accepted. Another local
user cannot complete the login, but can make it wait or fail; run `daytona
login` again then.
