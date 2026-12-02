**A dropped watch or log stream is reported in the SDK's words** — a
filesystem watch or a followed process log whose connection is cut mid-body
now ends with `ConnectionError("filesystem watch stream failed")` /
`ConnectionError("process log stream failed; resume from the last event's cursor")`,
with the HTTP library's error as the cause, instead of that library's text
(`peer closed connection without sending complete message body`,
`terminated`, `unexpected EOF`). The class and source are unchanged. Python,
TypeScript and Go.
