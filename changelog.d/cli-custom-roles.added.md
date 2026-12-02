**CLI custom roles** — `role get`, `role create`, `role update` (with
`--dry-run`, which shows how many members, service accounts and pending
invitations hold the role and how many API keys the change would revoke) and
`role delete` manage the organization's custom roles, and `role list --custom`
lists the organization's built-in and custom roles. `--role` on
`member update`, `invite create` and `service-account create` / `update` takes
a custom role's name as well as an id, never sends a name unresolved, and
refuses an unknown or ambiguous name before sending the change.
