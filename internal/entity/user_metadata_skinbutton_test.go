package entity

import (
	"math"
	"testing"
)

func TestValidSkinButton(t *testing.T) {
	if p := ValidSkinButton(0.5, 0.25); p == nil || p.X != 0.5 || p.Y != 0.25 {
		t.Fatalf("in range: %+v", p)
	}
	if p := ValidSkinButton(-3, 9); p == nil || p.X != 0.02 || p.Y != 0.98 {
		t.Fatalf("clamp: %+v", p)
	}
	if ValidSkinButton(math.NaN(), 0.5) != nil || ValidSkinButton(0.5, math.Inf(1)) != nil {
		t.Fatal("NaN/Inf must reset to the default corner")
	}
}
