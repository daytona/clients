**MCP path inputs that every JSON Schema validator accepts** — the Daytona MCP
and Sandbox MCP tools no longer advertise a `pattern` on their `path` and `cwd`
inputs. It used `\p{…}` Unicode classes, which Go and Unicode-mode JavaScript
accept but other JSON Schema validators reject as invalid, OpenAI's plugin tool
scan among them. The servers still refuse control, format and line-break
characters in these inputs, with a `BAD_REQUEST` error.
