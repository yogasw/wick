package credentialpause

import (
	"testing"
	"time"
)

func TestEvaluateUsesNewestActivity(t *testing.T) {
	now := time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC)
	old := now.Add(-10 * 24 * time.Hour)
	recent := now.Add(-2 * time.Hour)
	cases := []struct {
		name     string
		used     *time.Time
		resumed  *time.Time
		paused   *time.Time
		idleDays int
		want     Status
	}{
		{name: "idle", idleDays: 7, want: Idle},
		{name: "recent use", used: &recent, idleDays: 7, want: ""},
		{name: "recent resume", resumed: &recent, idleDays: 7, want: ""},
		{name: "policy off", idleDays: 0, want: ""},
		{name: "manual wins", used: &recent, paused: &recent, idleDays: 0, want: Manual},
	}
	for _, c := range cases {
		if got := Evaluate(now, old, c.used, c.paused, c.resumed, c.idleDays); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if !ActiveWithin(now, 24*time.Hour, old, &recent, nil) {
		t.Error("use two hours ago must be inside a one-day window")
	}
	if ActiveWithin(now, 24*time.Hour, old, nil, nil) {
		t.Error("creation ten days ago must be outside a one-day window")
	}
}
