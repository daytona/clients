**CLI preview URL expiry** — `daytona sandbox port preview-url` prints
`expires_at` when the preview token is a JWT with an `exp` claim, as the SDKs'
preview links report it; it is omitted for an opaque token.
