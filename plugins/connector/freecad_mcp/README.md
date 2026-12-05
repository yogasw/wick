# FreeCAD MCP

Install the release ZIP in Wick the same way as other connector plugins. Run
`list_tools` to see the upstream schemas and enable `call_tool` in the connector
settings to allow tool execution. The same executable inside that ZIP can also
run as a standalone MCP server. GitHub Releases also provides a direct binary
download for each target. On macOS and Linux, run `chmod +x ./freecad_mcp`
if your browser saves the file without execute permissions.

The executable needs a FreeCAD installation and the
[upstream FreeCAD MCP backend](https://github.com/sandraschi/freecad-mcp) on its
host. Install the upstream package into a Python environment or use its
packaged backend. Choose the plugin ZIP for your operating system and CPU.
FreeCAD needs a desktop session on that host if you enable GUI launch.

Create a JSON configuration using absolute host paths. For a packaged backend,
point `command` to its executable and set `args` to `["--mode", "stdio"]`.

```json
{
  "command": "/absolute/path/to/venv/bin/python",
  "args": ["-m", "freecad_mcp", "--mode", "stdio"],
  "freecad_path": "/absolute/path/to/FreeCAD",
  "work_dir": "/absolute/path/to/freecad-work",
  "auto_launch": true
}
```

For Wick plugin mode, save it as `config.json` in the plugin data directory
(`~/.<appName>/plugins/freecad_mcp/` by default). Wick's native connector starts
a backend session for each operation. For a persistent upstream session or
individual tool discovery, use the standalone server and register its URL as a
Custom MCP connector in Wick with Bearer authentication.

```sh
./freecad_mcp --stdio --config /absolute/path/to/config.json

export FREECAD_MCP_TOKEN='replace-with-your-token'
./freecad_mcp --port 8080 --auth --config /absolute/path/to/config.json
```

In stdio mode, set the executable as the client's command and use the flags
above as its arguments. In HTTP mode the MCP URL is
`http://127.0.0.1:8080/mcp`. Use a TLS reverse proxy if a client connects
from another machine. The token goes in `Authorization: Bearer <token>`.

With no config file, the executable looks for `python` on PATH and uses
`python -m freecad_mcp --mode stdio`. GUI launch is disabled by default.
