package upgrade

import "testing"

func TestDrainForceAddressedToPid(t *testing.T) {
	dir := t.TempDir()
	if DrainForceRequested(dir, 42) {
		t.Fatal("no request written, but one was reported")
	}
	if err := RequestDrainForce(dir, 42); err != nil {
		t.Fatal(err)
	}
	if !DrainForceRequested(dir, 42) {
		t.Fatal("request for this pid not seen")
	}
	if DrainForceRequested(dir, 43) {
		t.Fatal("request for another pid was honoured")
	}
	ClearDrainForce(dir)
	if DrainForceRequested(dir, 42) {
		t.Fatal("request survived ClearDrainForce")
	}
}

func TestDrainForceRejectsEmptyTarget(t *testing.T) {
	if err := RequestDrainForce("", 1); err == nil {
		t.Fatal("empty dir accepted")
	}
	if err := RequestDrainForce(t.TempDir(), 0); err == nil {
		t.Fatal("pid 0 accepted")
	}
}
