package nodeclient

import (
	"net/http"
	"testing"
	"time"
)

func TestGateBackoffRecoversFromABlipAndKeepsTheHourCeiling(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b := newGateBackoff()
	b.now = func() time.Time { return now }
	b.jitter = func(time.Duration) time.Duration { return 0 }
	fail := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}}
	b.finish(false, 0, fail, nil)
	if got := b.until.Sub(now); got != 30*time.Second {
		t.Fatalf("first outage delay = %v, want 30s", got)
	}
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	for i, w := range want {
		now = b.until
		probe, gen, err := b.begin()
		if err != nil || !probe {
			t.Fatalf("probe %d not admitted: %v", i, err)
		}
		b.finish(probe, gen, fail, nil)
		if got := b.until.Sub(now); got != w {
			t.Fatalf("delay after failed probe %d = %v, want %v", i+1, got, w)
		}
	}
	// An explicit Retry-After longer than the schedule still wins.
	now = b.until
	probe, gen, _ := b.begin()
	b.finish(probe, gen, &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"7200"}}}, nil)
	if got := b.until.Sub(now); got != 2*time.Hour {
		t.Fatalf("Retry-After ignored: %v", got)
	}
	// A successful probe closes the circuit.
	now = b.until
	probe, gen, _ = b.begin()
	b.finish(probe, gen, &http.Response{StatusCode: http.StatusOK}, nil)
	if b.failures != 0 || b.pending() != nil {
		t.Fatal("successful probe must close the circuit")
	}
}
