package agents

import (
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/provider"
)

func TestUsageHistoryOf(t *testing.T) {
	defer provider.SetUsageRecordRootForTest(t.TempDir())()
	ins := provider.Instance{Type: provider.TypeClaude, Name: "acme"}
	now := time.Now()
	if h := usageHistoryOf(ins, now); h != nil {
		t.Fatalf("history without readings: %+v", h)
	}
	reset := now.Add(72 * time.Hour)
	for i, u := range []float64{10, 20, 35} {
		rec := provider.UsageRecord{Provider: "claude/acme", TakenAt: now.Add(time.Duration(i-3) * time.Hour), Source: "probe",
			Windows: []provider.UsageRecordWindow{{Key: "seven_day", Utilization: u, ResetsAt: reset}}}
		if err := provider.WriteUsageRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	h := usageHistoryOf(ins, now)
	if h == nil || len(h.Days) == 0 || h.DayStartHour != reset.In(time.Local).Hour() {
		t.Fatalf("history = %+v", h)
	}
	var used float64
	for _, d := range h.Days {
		for _, w := range d.Windows {
			used += w.Used
		}
	}
	if used != 25 {
		t.Fatalf("used across days = %v, want 25", used)
	}
}

func TestUsageSeriesOf(t *testing.T) {
	defer provider.SetUsageRecordRootForTest(t.TempDir())()
	ins := provider.Instance{Type: provider.TypeClaude, Name: "acme"}
	now := time.Now()
	if s := usageSeriesOf(ins, now); s != nil {
		t.Fatalf("series without readings: %+v", s)
	}
	reset := now.Add(2 * time.Hour).UTC().Truncate(time.Second)
	for i, u := range []float64{40, 55, 0} {
		rec := provider.UsageRecord{Provider: "claude/acme", TakenAt: now.Add(time.Duration(i-3) * time.Minute), Source: "probe",
			Windows: []provider.UsageRecordWindow{{Key: "five_hour", Utilization: u, ResetsAt: reset}}}
		if err := provider.WriteUsageRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	s := usageSeriesOf(ins, now)
	if len(s) != 1 || s[0].Key != "five_hour" || len(s[0].Points) != 3 {
		t.Fatalf("series = %+v", s)
	}
	if s[0].Points[1].Pct != 55 || s[0].Points[2].Pct != 0 {
		t.Fatalf("points = %+v, want the drop to 0 kept", s[0].Points)
	}
	if s[0].ResetsAt != reset.Format(time.RFC3339) {
		t.Fatalf("resets_at = %q", s[0].ResetsAt)
	}
}

func TestThinUsagePointsKeepsLast(t *testing.T) {
	var p []usageSeriesPointDTO
	for i := 0; i < 10; i++ {
		p = append(p, usageSeriesPointDTO{T: int64(i), Pct: float64(i)})
	}
	got := thinUsagePoints(p, 4)
	if len(got) != 4 || got[0].T != 0 || got[3].T != 9 {
		t.Fatalf("thin = %+v", got)
	}
}
