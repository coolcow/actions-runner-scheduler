# Programs use the REST API; MCP is a client of it

Everything a program can do with the overview goes through `/api/v1`, described by `openapi.json`, and that API only grows. The MCP server is an example in its own module that calls this API and holds no secret. MCP once lived inside the overview, which tied a fast-moving protocol to the binary that runs on every node.

## Considered Options

- **MCP inside the scheduler binary:** dropped. It made the MCP protocol part of the binary on every node, and other clients had nothing stable to use.
