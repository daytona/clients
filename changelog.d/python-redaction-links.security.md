**Python: more credentials out of diagnostics** — the generated wire models
for signed file links (`url`, `signature`), invitation links (`accept_url`),
sandbox event tickets (`ticket`), SSO setup links and billing sessions
(`url`), hosted invoice and receipt links (`invoice_url`, `receipt_url`,
`file_url`), and git config reads and writes (`value`) now show `<redacted>`
for those fields in `to_str()`, `str()` and `repr()`, also inside charge and
invoice pages. Serialization (`to_dict()`, `to_json()`, `model_dump()`) still
carries the real values.
