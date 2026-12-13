// Command secure_exchange runs a fixed Wick connector. The same binary
// can host the transfer page independently of Wick's idle connector pool.
package main

import (
	_ "embed"
	"log"
	"os"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

//go:embed wick-exchange
var helper []byte

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--print-cli" {
		if _, err := os.Stdout.Write(helper); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--web" {
		if err := runWeb(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	wickplugin.DeclareHostAccess([]string{wickplugin.ScopeHostHTTPMount, wickplugin.ScopeHostHTTPMountPublic, wickplugin.ScopeHostEventsPublish}, nil)
	wickplugin.Serve(Module())
}
