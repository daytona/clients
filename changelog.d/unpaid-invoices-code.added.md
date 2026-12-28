**`UNPAID_INVOICES` error code** — the SDKs recognize the API's
`UNPAID_INVOICES` (HTTP 409): a plan change is refused because the
organization has unpaid invoices that its payment method could not pay. Python
and TypeScript raise `UnpaidInvoicesError`, a `ConflictError`, and list the
code in `codes`; in Go, match `ErrUnpaidInvoices`.
