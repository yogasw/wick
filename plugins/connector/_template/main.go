// Command _template is the starter for a new wick connector plugin.
//
// To make your own connector:
//  1. Copy this folder:  cp -r connector/_template connector/<your-name>
//  2. Edit connector.go — change Meta.Key/Name and the operations.
//  3. Set VERSION (e.g. 0.1.0).
//  4. Build:   wick plugin build <your-name> --target linux/arm64
//
// Define connector operations in Module(). Serve uses them for the Wick host
// protocol, --dump-manifest, and standalone MCP (--stdio or --port with --auth).
// Rebuild existing connectors against this SDK to enable standalone mode.
package main

import (
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func main() {
	wickplugin.Serve(Module())
}
