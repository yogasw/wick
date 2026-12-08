package provider

import (
	"testing"
	"time"
)

func TestUsageRecordWriteReadPrune(t *testing.T) {
	defer SetUsageRecordRootForTest(t.TempDir())()
	base := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		r := UsageRecord{Provider: "claude/acme", TakenAt: base.Add(time.Duration(i) * time.Hour), Source: "probe",
			Windows: []UsageRecordWindow{{Key: "seven_day", Utilization: float64(10 * i)}}}
		if err := WriteUsageRecord(r); err != nil {
			t.Fatal(err)
		}
	}
	all, err := ReadUsageRecords("claude/acme", time.Time{}, time.Time{}, 0)
	if err != nil || len(all) != 5 || all[0].Windows[0].Utilization != 0 || all[4].Windows[0].Utilization != 40 {
		t.Fatalf("read all = %+v, %v", all, err)
	}
	mid, _ := ReadUsageRecords("claude/acme", base.Add(time.Hour), base.Add(3*time.Hour), 0)
	if len(mid) != 2 {
		t.Fatalf("range = %d, want 2", len(mid))
	}
	if last, ok := LastUsageRecord("claude/acme"); !ok || last.Windows[0].Utilization != 40 {
		t.Fatalf("last = %+v %v", last, ok)
	}
	if n := PruneUsageRecords("claude/acme", base.Add(2*time.Hour)); n != 2 {
		t.Fatalf("pruned %d, want 2", n)
	}
	if rs, _ := ReadUsageRecords("claude/acme", time.Time{}, time.Time{}, 0); len(rs) != 3 {
		t.Fatalf("after prune %d", len(rs))
	}
	if _, err := ReadUsageRecords("../etc", time.Time{}, time.Time{}, 0); err == nil {
		t.Fatal("bad key accepted")
	}
	if rs, err := ReadUsageRecords("claude/none", time.Time{}, time.Time{}, 0); err != nil || rs != nil {
		t.Fatalf("missing dir = %v %v", rs, err)
	}
}

func TestUsageRecordPolicyAndKeys(t *testing.T) {
	p := UsageRecordPolicyOf(Instance{})
	if p.Enabled || p.Every != time.Hour {
		t.Fatalf("defaults = %+v", p)
	}
	ins := Instance{Type: TypeClaude}
	ApplyInstanceConfigKey(&ins, "usage_record", "true")
	ApplyInstanceConfigKey(&ins, "usage_record_minutes", "30")
	p = UsageRecordPolicyOf(ins)
	if !p.Enabled || p.Every != 30*time.Minute {
		t.Fatalf("applied = %+v", p)
	}
	if ValidateInstanceConfigKey("usage_record_minutes", "abc") == nil || ValidateInstanceConfigKey("usage_record_minutes", "-1") == nil {
		t.Fatal("bad value accepted")
	}
	if err := ValidateInstanceConfigKey("usage_record_minutes", ""); err != nil {
		t.Fatal(err)
	}
	if !UsageSupported(TypeClaude) || UsageSupported(TypeGemini) {
		t.Fatal("UsageSupported")
	}
}

func TestRecentUsageRecordsCache(t *testing.T) {
	dir := t.TempDir()
	defer SetUsageRecordRootForTest(dir)()
	now := time.Now().UTC().Truncate(time.Second)
	old := UsageRecord{Provider: "claude/acme", TakenAt: now.Add(-10 * 24 * time.Hour), Source: "probe"}
	first := UsageRecord{Provider: "claude/acme", TakenAt: now.Add(-2 * time.Hour), Source: "probe"}
	for _, r := range []UsageRecord{old, first} {
		if err := WriteUsageRecord(r); err != nil {
			t.Fatal(err)
		}
	}
	if rs := RecentUsageRecords("claude/acme", time.Time{}); len(rs) != 1 || !rs[0].TakenAt.Equal(first.TakenAt) {
		t.Fatalf("first load = %+v", rs)
	}
	// a write after the load lands in memory without another disk read
	if err := WriteUsageRecord(UsageRecord{Provider: "claude/acme", TakenAt: now, Source: "observed"}); err != nil {
		t.Fatal(err)
	}
	if rs := RecentUsageRecords("claude/acme", now.Add(-time.Hour)); len(rs) != 1 || rs[0].Source != "observed" {
		t.Fatalf("after write = %+v", rs)
	}
}
