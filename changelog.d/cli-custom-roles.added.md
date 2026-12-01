**CLI custom roles** — `role get`, `role create`, `role update` (with
`--dry-run`, which shows the members, service accounts and pending
invitations a change affects and the API keys it would revoke) and
`role delete` manage the organization's custom roles, and `role list --custom`
lists the organization's built-in and custom roles. `--role` on
`member update`, `invite create` and `service-account create` / `update` takes
a custom role's name as well as an id, and refuses an unknown or ambiguous
name before sending the change.
