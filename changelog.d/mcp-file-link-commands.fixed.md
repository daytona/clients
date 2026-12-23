**MCP file link commands** — `sandbox_upload_url` and `sandbox_download_url`
return a `curl` command only when the sandbox file name is one plain local
file name on every client and the name and link hold no single quote or
control character, so the command is one statement with a local name in the
current folder in POSIX shells and PowerShell. Otherwise they return the link
alone, with a note; the `command` field is then absent.
