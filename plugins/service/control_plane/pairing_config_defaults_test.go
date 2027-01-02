package main

import "testing"

func TestJoinR2RuntimeOnByDefault(t *testing.T) {
	for v, want := range map[string]bool{"": true, "true": true, " TRUE ": true, "1": true, "on": true, "false": false, "False": false, "0": false, " off ": false, "no": false, "garbage": true} {
		c := newPairingController(func(k string) string {
			if k == cfgJoinR2Runtime {
				return v
			}
			return ""
		}, nil)
		if got := c.joinR2RuntimeEnabled(); got != want {
			t.Fatalf("join_r2_restore_runtime=%q: enabled=%t, want %t", v, got, want)
		}
	}
}

func TestConfigSwitchKeepsDefault(t *testing.T) {
	if configSwitch("", false) || !configSwitch("", true) || configSwitch("maybe", false) || !configSwitch("yes", false) || configSwitch("false", true) {
		t.Fatal("configSwitch must keep the default for empty/unknown values and honour explicit ones")
	}
}

func TestManifestDefaultsNeedNoAdminStep(t *testing.T) {
	seen := map[string]string{}
	for _, c := range Module().Configs {
		seen[c.Key] = c.Value
	}
	if v, ok := seen[cfgJoinR2Runtime]; !ok || v != "true" {
		t.Fatalf("%s manifest default = %q, want \"true\"", cfgJoinR2Runtime, v)
	}
	for _, k := range []string{cfgJoinR2Scratch, cfgMirrorRuntime} {
		if v, ok := seen[k]; !ok || v != "" {
			t.Fatalf("%s must be declared with an empty default (plugin-side default applies), got %q ok=%t", k, v, ok)
		}
	}
}
