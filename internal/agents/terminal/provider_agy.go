package terminal

import provider "github.com/yogasw/wick/internal/agents/provider"

func init() {
	Register(provider.TypeAgy, Provider{Commands: func(provider.Instance) []Command {
		return []Command{
			{Key: "tui", Label: "agy"},
		}
	}})
}
