**`start()` / `Start` on a started sandbox honours a close during its read** — when the
client was closed while `start()` read a sandbox that turned out to be
`started` already, the call could return success; it now fails with the
client-closed error (TypeScript `ClientClosedError`, Go `ErrClientClosed`), as
every other wait does. TypeScript and Go; Python already did.
