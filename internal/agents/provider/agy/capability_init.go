package agy

import "github.com/yogasw/wick/internal/agents/capability"

// agy has no tool hook wick can install, so the command gate cannot
// intercept it; headless permission rules live in agy's own settings.json.
func init() {
	capability.Register("agy", capability.Capability{
		HookSupported:  false,
		InterceptScope: "none",
	})
}
