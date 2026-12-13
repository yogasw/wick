// Command obsidian provides Wick access to an Obsidian vault stored on GitHub.
package main

import wickplugin "github.com/yogasw/wick/pkg/plugin"

func main() { wickplugin.Serve(Module()) }
