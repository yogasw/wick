package main

import (
	"net/http"
	"testing"
)

func TestModuleOpsAndHostDoors(t *testing.T) {
	m := Module()
	if m.Meta.Key != "plugin_manager" || !m.Meta.Fixed {
		t.Fatalf("meta: key=%q fixed=%v", m.Meta.Key, m.Meta.Fixed)
	}
	ops := map[string]bool{}
	for _, cat := range m.Operations {
		for _, op := range cat.Ops {
			ops[op.Key] = op.Destructive
		}
	}
	for _, want := range []string{"plugin_list", "plugin_install", "plugin_remove"} {
		if _, ok := ops[want]; !ok {
			t.Fatalf("missing op %s (have %v)", want, ops)
		}
	}
	if !ops["plugin_remove"] || ops["plugin_list"] || ops["plugin_install"] {
		t.Fatalf("only plugin_remove is destructive: %v", ops)
	}

	// Every call the ops make must be one of the declared Rest doors.
	declared := map[string]bool{}
	for _, r := range hostResources.Rest {
		declared[r.Method+" "+r.Path] = true
	}
	for _, d := range []string{
		http.MethodGet + " /manager/api/user-plugins",
		http.MethodPost + " /manager/api/user-plugins/install",
		http.MethodPost + " /manager/api/user-plugins/*/remove",
	} {
		if !declared[d] {
			t.Fatalf("host door %q not declared", d)
		}
	}
}
