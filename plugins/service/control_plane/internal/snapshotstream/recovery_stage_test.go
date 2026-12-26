package snapshotstream

import (
	"errors"
	"strings"
	"testing"
)

func TestRecoveryStageSafeErrorPreservesCause(t *testing.T) {
	raw := errors.New("private path and protected data")
	wrapped := AtRecoveryStage("spool-decode", raw)
	if !errors.Is(wrapped, raw) || RecoveryStage(wrapped) != "spool-decode" {
		t.Fatal("stage or error identity lost")
	}
	joined := errors.Join(wrapped, errors.New("private cleanup path"))
	outer := AtRecoveryStage("source-lease", joined)
	if RecoveryStage(outer) != "spool-decode" || !errors.Is(outer, raw) || strings.Contains(outer.Error(), "private") {
		t.Fatal("nested diagnostic is not safe")
	}
	unknown := AtRecoveryStage("private path", raw)
	if RecoveryStage(unknown) != "" || strings.Contains(unknown.Error(), "private") || !errors.Is(unknown, raw) {
		t.Fatal("arbitrary stage leaked")
	}
	if AtRecoveryStage("scratch", nil) != nil {
		t.Fatal("successful operation became a failure")
	}
}
