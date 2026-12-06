//go:build !windows

package plugin

func enableMCPPromptOutput(uintptr) (func(), error) {
	return func() {}, nil
}
