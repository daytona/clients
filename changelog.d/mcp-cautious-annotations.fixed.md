**Accurate MCP hints for creating sandboxes and sharing links** —
`sandbox_create` is now marked destructive and open-world: its timeouts delete
the sandbox, and its `image` can import from any registry.
`sandbox_preview_url`, `sandbox_upload_url` and `sandbox_download_url` are
open-world, since anyone holding their links can use them, and
`sandbox_upload_url` is destructive, since an upload replaces an existing file.
With API writes on, `daytona_api_write` is open-world too: it can import an
image from any registry, mint preview links and make ports public. The tools
behave as before; clients that ask before destructive or open-world calls now
ask before these too.
