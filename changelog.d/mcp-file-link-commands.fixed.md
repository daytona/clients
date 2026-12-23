**MCP file link commands** — `sandbox_upload_url` and `sandbox_download_url`
return a `curl` command only when the sandbox file name is a plain local file
name on every client made only of ASCII letters, digits and `.`, `_`, `+`,
`-`, not ending in `.`, and the link holds only URL characters and `{` `}`. The command is meant for POSIX
shells and PowerShell (as `curl.exe`, Windows PowerShell 5.1 included), not
`cmd.exe`. Otherwise `command` is an empty string and `note` says why:
download `url` to a local file name you choose, or upload by sending your
file to `url` as the multipart form field `file`.
