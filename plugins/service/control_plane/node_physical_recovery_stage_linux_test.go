//go:build linux && !android

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestPhysicalRecoveryStageObservationContainsNoUnderlyingError(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err = recordPhysicalRecoveryStage(dir, snapshotstream.AtRecoveryStage("spool-decode", errors.New("protected path"))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir.Name(), physicalRecoveryStageFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err = json.Unmarshal(raw, &m); err != nil || len(m) != 2 || m["stage"] != "spool-decode" {
		t.Fatal("unexpected diagnostic observation")
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("observation not private")
	}
	if err = recordPhysicalRecoveryStage(dir, nil); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &m) != nil || m["stage"] != "setup-returned" {
		t.Fatal("stage not refreshed")
	}
	if err = replacePhysicalMetadata(dir, "identity.json", []byte("bad")); err == nil {
		t.Fatal("credential replacement allowed")
	}
}
