package logintty

import (
	"testing"
	"time"
)

func TestParseAgyUsage(t *testing.T) {
	out := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Models A","buckets":[{"id":"a-weekly","window":"weekly","remaining_fraction":0.75,"reset_time":"2026-01-08T00:00:00Z"}]}]}}}`
	ws, err := parseAgyUsage([]byte(out), time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 1 || ws[0].Key != "seven_day" || ws[0].Utilization != 25 || ws[0].ResetsAt.IsZero() {
		t.Fatalf("windows = %+v", ws)
	}
	if _, err := parseAgyUsage([]byte(`{"status":"ERROR","response":"not logged in"}`), time.Now()); err == nil {
		t.Fatal("an error status must fail")
	}
}
