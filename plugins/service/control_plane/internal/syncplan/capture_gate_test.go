package syncplan

import (
	"errors"
	"testing"
)

func TestRequireFullCaptureOnlyExplicitAll(t *testing.T) {
	if err := RequireFullCapture(Selection{Mode: All}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Selection{
		{}, {Mode: Exclude}, {Mode: Connector}, {Mode: Custom},
		{Mode: All, Include: []string{"connectors"}},
		{Mode: All, Exclude: []string{"history"}},
		{Mode: "ALL"},
	} {
		if err := RequireFullCapture(s); !errors.Is(err, ErrFilteredCaptureUnsupported) {
			t.Fatalf("expected fail-closed capture selection, got %v", err)
		}
	}
}
