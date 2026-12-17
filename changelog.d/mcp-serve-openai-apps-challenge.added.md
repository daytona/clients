**OpenAI domain verification for `daytona mcp serve`** — the hosted operator
setting `DAYTONA_MCP_OPENAI_APPS_CHALLENGE`, trimmed like the other settings,
is served exactly, as plain text, at `/.well-known/openai-apps-challenge`,
where OpenAI checks the token it issues before it lists an MCP server as a
ChatGPT or Codex plugin. Unset, the path is `404`; a malformed value stops the
server at startup, and the Sandbox MCP (`--sandbox-token-issuer`) refuses the
setting.
