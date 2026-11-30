**CLI preview URL expiry** — `daytona sandbox port preview-url` prints
`expires_at` when the preview token is a JWT whose `exp` claim is a positive
number (up to the year 9999), as the SDKs' preview links report it. An opaque
token, or an `exp` that is missing, not a number, zero, negative or out of
range, prints no `expires_at`.
