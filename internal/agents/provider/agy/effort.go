package agy

import "github.com/yogasw/wick/internal/agents/provider"

// agy takes `--effort <id>`; which ids a model accepts varies, and the CLI
// does not report a default, so none is claimed.
func init() {
	provider.RegisterEffortResolver(provider.TypeAgy,
		provider.StaticEffortResolver("agy --effort", "", "low", "medium", "high", "xhigh", "max"))
}
