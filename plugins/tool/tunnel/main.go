// Command tunnel manages OpenAI Secure MCP Tunnel and Cloudflare Tunnel
// clients from Wick's normal tool surface.
package main

import (
	"github.com/yogasw/wick/pkg/plugin/toolplugin"
)

var tunnelController *controller

func main() {
	tunnelController = newController(persistentDataDir())
	go tunnelController.run()
	toolplugin.ServeTool(module(), toolplugin.KeepWarm())
}
