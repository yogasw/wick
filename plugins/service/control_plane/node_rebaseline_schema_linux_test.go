//go:build linux && !android

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

func TestRebaselineSchemaTriggerExactAndLegacy(t *testing.T) {
	old, target, other := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	drift := &sqlitepages.VerifiedSchemaDriftError{TargetSHA256: target}
	if !rebaselineSchemaTriggerAllowed(old, old, sqlitepages.ErrDeltaBudget) || !rebaselineSchemaTriggerAllowed(old, target, drift) {
		t.Fatal("exact legacy or drift trigger rejected")
	}
	for _, test := range []struct {
		target string
		err    error
	}{{old, drift}, {target, sqlitepages.ErrDeltaBudget}, {other, drift}, {target, sqlitepages.ErrVerifiedSchemaDrift}, {target, snapshot.ErrOfflineRestoreStructure}, {target, sqlitepages.ErrCapture}, {"", drift}} {
		if rebaselineSchemaTriggerAllowed(old, test.target, test.err) {
			t.Fatal("unverified schema trigger accepted")
		}
	}
	a := rebaselineSourceAnchor{Format: rebaselineSourceAnchorFormat}
	raw, e := json.Marshal(a)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(raw), "targetSchemaSHA256") || a.schemaTarget(old) != old {
		t.Fatal("legacy anchor wire changed")
	}
	a.TargetSchemaSHA256 = &target
	raw, e = json.Marshal(a)
	if e != nil {
		t.Fatal(e)
	}
	var got rebaselineSourceAnchor
	if !decodeCanonicalBaseline(raw, &got) || got.schemaTarget(old) != target {
		t.Fatal("exact target pin not retained")
	}
}
