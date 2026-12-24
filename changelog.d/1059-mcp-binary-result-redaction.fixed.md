**MCP image results without the request credential** — Both MCP servers now
check image, audio and embedded binary content in a tool result for the
request's own credentials, as they already did for text: a block that holds
one, such as a file `sandbox_read_file` returns as an image, is replaced by a
note saying it was withheld. Text fields of embedded resources and resource
links are scrubbed to `[redacted]`.
