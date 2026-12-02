**Secret attachments** — Python, TypeScript and Go can attach a stored project
secret under a different environment variable when creating a sandbox or replacing
its secrets. Plain-name inputs remain supported. Creation rejects empty attachment
names. Python and TypeScript reject lone surrogates in secret names and aliases
before sending a request. Aliased attachments require server support.
