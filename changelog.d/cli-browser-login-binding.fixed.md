**CLI: browser login is bound to the client that opened its link** —
`daytona login` now opens (and prints) a one-time sign-in link on
`127.0.0.1` that sends the browser on to the identity provider, instead of
the provider's authorization URL. The login is bound to the first client
that receives that link's response, and the sign-in response is accepted
only from it; the login stops without saving anything when a second client
opens the link before the CLI saves the sign-in. On Linux, while the
system's socket tables (`/proc/net`) were readable when the login started,
requests to the login's port that the tables list as another user's (over
IPv4 or IPv6) are refused, and so are requests that cannot be checked
because the tables cannot be read at that moment. Requests relayed by root
on loopback (WSL 2, container port proxies), the invoking user's browser
under `sudo daytona login`, and requests whose owner the tables do not list
(such as WSL 2's mirrored networking) are accepted. Without readable tables
at start, and on macOS and Windows, requests are not checked by owner. Local
processes can still make the login wait or fail; run `daytona login` again
then. On a shared machine, prefer `daytona login --device`.
