package agents

import (
	"context"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/provider/logintty"
)

// fakeUsageRecorder records into memory; identity is "acct:<name>" except
// for the sharer, which logs in as its owner.
func fakeUsageRecorder(now *time.Time, enabled, all *bool, probeErr *string) (*usageRecorder, map[string][]provider.UsageRecord, *int) {
	stored := map[string][]provider.UsageRecord{}
	probes := 0
	var r *usageRecorder
	r = &usageRecorder{
		now:      func() time.Time { return *now },
		settings: func() (bool, bool) { return *enabled, *all },
		instances: func() ([]provider.Instance, error) {
			return []provider.Instance{
				{Type: provider.TypeClaude, Name: "on", UsageRecord: true},
				{Type: provider.TypeClaude, Name: "off"},
				{Type: provider.TypeClaude, Name: "sharer", UsageRecord: true, AuthFrom: "on"},
				{Type: provider.TypeGemini, Name: "nousage", UsageRecord: true},
				{Type: provider.TypeClaude, Name: "disabled", UsageRecord: true, Disabled: true},
			}, nil
		},
		identity: func(ins provider.Instance) string {
			if ins.AuthFrom != "" {
				return "acct:" + ins.AuthFrom
			}
			return "acct:" + ins.Name
		},
		probe: func(_ context.Context, ins provider.Instance) string {
			probes++
			if *probeErr != "" {
				return *probeErr
			}
			// a good answer lands through the hook, like the real cache
			r.onReading("acct:"+ins.Name, "probe", []logintty.UsageWindow{{Key: "seven_day", Utilization: 10}}, *now)
			return ""
		},
		write: func(rec provider.UsageRecord) error {
			stored[rec.Provider] = append(stored[rec.Provider], rec)
			return nil
		},
		last: func(key string) (provider.UsageRecord, bool) {
			rs := stored[key]
			if len(rs) == 0 {
				return provider.UsageRecord{}, false
			}
			return rs[len(rs)-1], true
		},
		prune: func(string, time.Time) int { return 0 },
	}
	return r, stored, &probes
}

func TestUsageRecorderHook(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	enabled, all, probeErr := false, false, ""
	r, stored, _ := fakeUsageRecorder(&now, &enabled, &all, &probeErr)
	reset := now.Add(72 * time.Hour)
	ws := func(u float64) []logintty.UsageWindow {
		return []logintty.UsageWindow{{Key: "seven_day", Utilization: u, ResetsAt: reset}, {Key: "", Error: "placeholder"}}
	}

	r.onReading("acct:on", "probe", ws(40), now)
	if len(stored) != 0 {
		t.Fatalf("recorded while off: %+v", stored)
	}
	enabled = true
	r.onReading("acct:on", "probe", ws(40), now)
	if rs := stored["claude/on"]; len(rs) != 1 || rs[0].Source != "probe" || len(rs[0].Windows) != 1 {
		t.Fatalf("first = %+v", rs)
	}
	// same whole percent within the interval: skipped
	now = now.Add(5 * time.Minute)
	r.onReading("acct:on", "observed", ws(40.4), now)
	if len(stored["claude/on"]) != 1 {
		t.Fatalf("unchanged reading saved: %d", len(stored["claude/on"]))
	}
	// moved a whole percent: saved at once
	r.onReading("acct:on", "observed", ws(41.2), now)
	if rs := stored["claude/on"]; len(rs) != 2 || rs[1].Source != "observed" {
		t.Fatalf("change not saved: %+v", rs)
	}
	// unchanged but older than the interval: saved again
	now = now.Add(61 * time.Minute)
	r.onReading("acct:on", "observed", ws(41.2), now)
	if len(stored["claude/on"]) != 3 {
		t.Fatalf("stale reading not refreshed: %d", len(stored["claude/on"]))
	}
	// unticked provider is out unless all providers
	r.onReading("acct:off", "probe", ws(5), now)
	if len(stored["claude/off"]) != 0 {
		t.Fatal("unticked provider recorded")
	}
	all = true
	r.onReading("acct:off", "probe", ws(5), now)
	if len(stored["claude/off"]) != 1 {
		t.Fatal("all providers did not cover the unticked one")
	}
	if len(stored["claude/sharer"]) != 0 {
		t.Fatal("sharer recorded twice")
	}
}

func TestUsageRecorderFallback(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	enabled, all, probeErr := true, false, ""
	r, stored, probes := fakeUsageRecorder(&now, &enabled, &all, &probeErr)

	r.tick(context.Background())
	if *probes != 1 || len(stored["claude/on"]) != 1 || stored["claude/on"][0].Source != "probe" {
		t.Fatalf("first fallback: probes=%d %+v", *probes, stored)
	}
	now = now.Add(30 * time.Minute)
	r.tick(context.Background())
	if *probes != 1 {
		t.Fatalf("probed inside the interval: %d", *probes)
	}
	// a failed check is saved as an error file, restarting the interval
	now = now.Add(31 * time.Minute)
	probeErr = "429 rate limited"
	r.tick(context.Background())
	if rs := stored["claude/on"]; *probes != 2 || len(rs) != 2 || rs[1].Error != "429 rate limited" || rs[1].Source != "fallback" {
		t.Fatalf("failed fallback: probes=%d %+v", *probes, rs)
	}
	r.tick(context.Background())
	if *probes != 2 {
		t.Fatalf("retried at once after a failure: %d", *probes)
	}
	// a hook reading after an error file is always saved
	probeErr = ""
	r.onReading("acct:on", "observed", []logintty.UsageWindow{{Key: "seven_day", Utilization: 10}}, now)
	if len(stored["claude/on"]) != 3 {
		t.Fatalf("reading after error not saved: %+v", stored["claude/on"])
	}
}

func TestUsageRecordChangedAndReset(t *testing.T) {
	t0 := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	w := func(u float64, r time.Time) []provider.UsageRecordWindow {
		return []provider.UsageRecordWindow{{Key: "w", Utilization: u, ResetsAt: r}}
	}
	if usageRecordChanged(w(40.1, t0), w(40.9, t0)) {
		t.Fatal("same whole percent counted as change")
	}
	if !usageRecordChanged(w(40, t0), w(41, t0)) || !usageRecordChanged(w(40, t0), w(40, t0.Add(time.Hour))) {
		t.Fatal("change missed")
	}
	if !usageRecordReset(w(90, t0), w(1, t0.Add(7*24*time.Hour))) || usageRecordReset(w(90, t0), w(92, t0)) {
		t.Fatal("reset detection")
	}
}

func TestUsageCacheHandsGoodReadingsToHook(t *testing.T) {
	c := newUsageCache(time.Minute)
	c.save = nil
	c.load = func(string) (provider.UsageDisk, bool) { return provider.UsageDisk{}, false }
	var got []string
	c.onGood = func(key, source string, ws []logintty.UsageWindow, _ time.Time) {
		got = append(got, key+"/"+source)
	}
	c.store("k", []logintty.UsageWindow{{Key: "five_hour", Utilization: 3}}, nil)
	c.observe("k", []logintty.UsageWindow{{Key: "five_hour", Utilization: 9}})
	c.store("k", nil, context.DeadlineExceeded)
	if len(got) != 2 || got[0] != "k/probe" || got[1] != "k/observed" {
		t.Fatalf("hook calls = %v", got)
	}
}
