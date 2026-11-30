**`WEBHOOKS_NOT_CONFIGURED`, `WEBHOOKS_NOT_INITIALIZED` and
`WEBHOOKS_PROVIDER_UNAVAILABLE` error codes** — the SDKs recognize the API's
codes for organization webhooks: `WEBHOOKS_NOT_CONFIGURED` (501) raises
`NotSupportedError`, `WEBHOOKS_NOT_INITIALIZED` (409) raises `ConflictError`
and `WEBHOOKS_PROVIDER_UNAVAILABLE` (502) raises `InternalServerError`. In Go,
match `ErrWebhooksNotConfigured`, `ErrWebhooksNotInitialized` and
`ErrWebhooksProviderUnavailable`.
