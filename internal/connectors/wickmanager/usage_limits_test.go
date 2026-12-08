package wickmanager

import (
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/provider"
)

func TestUsageLimitBuckets(t *testing.T) {
	loc := time.UTC
	reset1 := time.Date(2026, 1, 12, 6, 0, 0, 0, loc)
	reset2 := reset1.Add(7 * 24 * time.Hour)
	at := func(d, h int) time.Time { return time.Date(2026, 1, d, h, 0, 0, 0, loc) }
	w := func(u float64, r time.Time) []provider.UsageRecordWindow {
		return []provider.UsageRecordWindow{{Key: "seven_day", Utilization: u, ResetsAt: r}}
	}
	recs := []provider.UsageRecord{
		{TakenAt: at(10, 7), Windows: w(10, reset1)},
		{TakenAt: at(10, 20), Windows: w(25, reset1)},
		{TakenAt: at(11, 7), Windows: w(40, reset1)},
		{TakenAt: at(12, 5), Windows: w(90, reset1)},
		{TakenAt: at(12, 7), Windows: w(3, reset2)}, // reset in between
		{TakenAt: at(12, 9), Error: "boom"},
	}
	bs := provider.UsageRecordBuckets(recs, "day", 6, loc)
	if len(bs) != 3 {
		t.Fatalf("buckets = %d: %+v", len(bs), bs)
	}
	// day 10: 10 → 25, first bucket starts at its own first reading
	if u := bs[0].Windows[0]; u.First != 10 || u.Last != 25 || u.Used != 15 {
		t.Fatalf("day10 = %+v", u)
	}
	// day 11 (06:00 11 → 06:00 12): 25 → 40 → 90
	if u := bs[1].Windows[0]; u.First != 25 || u.Last != 90 || u.Used != 65 {
		t.Fatalf("day11 = %+v", u)
	}
	// day 12: reset, then 3
	if u := bs[2].Windows[0]; u.Resets != 1 || u.Used != 3 || u.Last != 3 || bs[2].Errors != 1 {
		t.Fatalf("day12 = %+v errors=%d", u, bs[2].Errors)
	}
	if hs := provider.UsageRecordBuckets(recs, "hour", 0, loc); len(hs) != 6 {
		t.Fatalf("hour buckets = %d", len(hs))
	}
}

func TestParseUsageLimitTime(t *testing.T) {
	for _, s := range []string{"2026-01-10", "2026-01-10T06:00", "2026-01-10T06:00:00+07:00"} {
		if _, err := parseUsageLimitTime(s, time.UTC); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	if _, err := parseUsageLimitTime("yesterday", time.UTC); err == nil {
		t.Error("garbage accepted")
	}
}
