package agy

import "github.com/yogasw/wick/internal/agents/provider"

// agy carries effort in the model id for the models it ships (see
// variants.go); other models take `--effort <id>`.
func init() {
	provider.RegisterEffortResolver(provider.TypeAgy, resolveEffort)
}
