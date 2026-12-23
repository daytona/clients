**MCP file link commands** — `sandbox_upload_url` and `sandbox_download_url`
return a `curl` command only when the sandbox file name is one plain local
file name on every client and the name and link hold no single quote or
control character, so the command is one statement with a local name in the
current folder in POSIX shells and PowerShell. Otherwise `command` is an empty
string and `note` says why; use `url` with a local file name you choose.
