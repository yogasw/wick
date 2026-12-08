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
