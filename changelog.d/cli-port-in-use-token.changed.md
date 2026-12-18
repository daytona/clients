**CLI `sandbox port in-use` token** — the sandbox access token
`daytona sandbox port in-use` mints for its toolbox request now grants no
operations, as `sandbox port list` already did, instead of `toolbox:exec`:
the port routes come with any sandbox access token. The README's
"Toolbox requests" table lists every toolbox command and its operations.
