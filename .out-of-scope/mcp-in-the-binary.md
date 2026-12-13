# MCP built into the scheduler or the overview

The binary that runs on every node does not speak MCP. The MCP server is the example in `examples/mcp`, a client of the REST API.

## Why this is out of scope

MCP once lived inside the overview. That tied a young, fast-moving protocol to the binary that runs on every node, and other programs had nothing stable to use. The REST API is the one interface. It only grows and is described by `openapi.json`. Any MCP server, this one or your own, can sit on top of it and hold no secret of its own (docs/adr/0009-rest-api-as-the-only-interface.md).

## Prior requests

None yet.
