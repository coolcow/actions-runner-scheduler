# Every token is derived from one secret

Node tokens and API tokens are `<name>.<HMAC-SHA256>` of the name (and, for API tokens, the level), keyed with the overview's secret. The overview and the coordinator check a token without any list or database. A node cannot claim another name, and the `revoked` lists in `view.json` retire a single token. A new token is one command away.

## Consequences

- Whoever holds the secret can mint every token, so it never leaves the overview stack.
- The API token label is `mcp-<level>` because API tokens began as tokens of a built-in MCP endpoint. Changing the label would invalidate every token already handed out.
