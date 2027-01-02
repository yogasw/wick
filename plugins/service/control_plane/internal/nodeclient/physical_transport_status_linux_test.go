//go:build linux && !android

package nodeclient

import (
	"errors"
	"testing"
)

func TestPhysicalTransportStatusNamesActionAndCode(t *testing.T) {
	var err error = &PhysicalTransportStatus{Action: "physical_delta_status", Status: 403}
	if !errors.Is(err, errPhysicalTransport) {
		t.Fatal("status refusal no longer a physical transport error")
	}
	want := "private physical delta transport unavailable: physical_delta_status answered http 403"
	if err.Error() != want {
		t.Fatalf("got %q want %q", err.Error(), want)
	}
}
