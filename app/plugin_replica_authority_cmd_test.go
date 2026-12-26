package app

import "testing"

func TestReplicaAuthorityLegacyAliases(t *testing.T) {
	for _, tc := range []struct{ canonical, legacy string }{
		{"replica-authority-init", "control-plane-provision-replica"},
		{"replica-authority-prepare", "control-plane-prepare-replica"},
		{"replica-authority-complete", "control-plane-complete-replica"},
	} {
		for _, name := range []string{tc.canonical, tc.legacy} {
			cmd, args, err := pluginCmd().Find([]string{name})
			if err != nil || len(args) != 0 || cmd.Name() != tc.canonical || !cmd.Hidden {
				t.Fatalf("%q did not resolve to hidden %q: %v", name, tc.canonical, err)
			}
			if err := cmd.RunE(cmd, nil); err == nil {
				t.Fatalf("%q accepted a request without protected paths", name)
			}
		}
	}
}
