// Command plugin_manager lets agents list, install and remove tool plugins
// for the person they act for. Every call goes through the Host API's Rest
// door to wick's own /manager/api/user-plugins as the acting user, so the
// same rules apply as in the browser: a non-admin installs catalog tool
// plugins only while Plugin auto install is on, and a new tool is personal to
// whoever installed it.
package main

import (
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func main() {
	wickplugin.DeclareHostAccess(hostScopes, hostResources)
	wickplugin.Serve(Module())
}
