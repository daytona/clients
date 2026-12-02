**Sandbox SSH gateway** — sandbox handles expose the SSH gateway of the
sandbox's region: `ssh_gateway_host` / `ssh_gateway_port` (Python),
`sshGatewayHost` / `sshGatewayPort` (TypeScript) and `Info().SSHGatewayHost` /
`SSHGatewayPort` (Go), as of the handle's last read (`get()` / `refresh_data()`
/ `refreshData()` / `Refresh` report them; list and search items may omit
them, and a handle from `create*()` / `fork()` / `Create` / `Fork` has none
until a read, so refresh it before connecting). With a token from
`create_access_token(operations=["ssh"])` / `createAccessToken({ operations: ['ssh'] })`
/ `CreateAccessToken`, connect with `ssh -p <port> '<sandbox id>#<token>@<host>'`.
A blank host or port 0 reads as not reported. They are not part of
`to_json()` / `toJSON()` / `ToJSON()`.
