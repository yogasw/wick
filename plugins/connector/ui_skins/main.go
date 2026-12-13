// Command ui_skins lets agents manage wick skins for the person they act
// for: list, read, validate, install and remove. Every call goes through the
// Host API's Rest door to wick's own /api/skins as the acting user, so the
// same rules apply as in the browser: personal skins belong to the caller,
// global skins need an admin.
package main

import (
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func main() {
	wickplugin.DeclareHostAccess(hostScopes, hostResources)
	wickplugin.Serve(Module())
}
