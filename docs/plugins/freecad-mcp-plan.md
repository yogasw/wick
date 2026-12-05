# FreeCAD MCP connector

## Plan

1. Add `freecad_mcp` to the connector plugins. Keep Wick's existing gRPC
   handshake and generated manifest so the current plugin installer can use it.
2. Make the executable inside the release ZIP serve FreeCAD tools via MCP
   `--stdio` or `--port 8080 --auth`. Require a bearer token and bind to
   loopback by default in HTTP mode. Take runtime settings from JSON.
3. Use the upstream FreeCAD MCP server for tool discovery and calls. Document
   the required FreeCAD installation and upstream backend command. Wick's
   Custom MCP connector can import the HTTP tool list individually.
4. Build through the existing plugin pipeline and open a PR to `develop`.
   Verify the manifest, argument handling, authentication and MCP tool calls
   with a fake CAD backend. A real CAD operation requires a FreeCAD host.
