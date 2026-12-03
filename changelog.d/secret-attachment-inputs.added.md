**Secret attachments** — Python, TypeScript and Go can attach a stored project
secret under a different environment variable when creating a sandbox or replacing
its secrets. Plain-name inputs remain supported. An empty `env` alias is sent as no
alias in all three SDKs, like an omitted one. Creation rejects empty attachment
names. Python and TypeScript reject lone surrogates in secret names and aliases
before sending a request. Aliased attachments require server support.
