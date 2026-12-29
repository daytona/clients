**Unpaid invoices on a plan change** — when the API returns
`UNPAID_INVOICES` (HTTP 409), Python and TypeScript raise
`UnpaidInvoicesError`, a `ConflictError`. In Go, use
`errors.Is(err, daytona.ErrUnpaidInvoices)`.
