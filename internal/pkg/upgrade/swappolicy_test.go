package upgrade

import (
	"slices"
	"testing"
)

func TestSwapWaitForDefaultIsAgentsOnly(t *testing.T) {
	if got := DefaultSwapWaitFor(); !slices.Equal(got, []string{"agents"}) {
		t.Fatalf("default = %v, want [agents]", got)
	}
}

func TestWaitedForFollowsChecklist(t *testing.T) {
	keys := []string{"agents"}
	cases := map[string]bool{
		"agent turns":        true,
		"delegations":        true,
		"workflow runs":      false,
		"scheduled messages": false,
		"cron jobs":          false,
		"connector ops":      false,
		// Not on the checklist: always waited for, as before.
		"http requests": true,
		"something new": true,
	}
	for name, want := range cases {
		if got := waitedFor(name, keys); got != want {
			t.Errorf("%s: waited = %v, want %v", name, got, want)
		}
	}
	if waitedFor("agent turns", []string{}) {
		t.Error("empty checklist still waits for agents")
	}
}

func TestBusyWaitedSkipsUnticked(t *testing.T) {
	tr := &Tracker{}
	tr.Add(Work{Name: "workflow runs", InFlight: func() int { return 2 }})
	tr.Add(Work{Name: "scheduled messages", InFlight: func() int { return 1 }})
	if b := tr.BusyWaited(); len(b) != 0 {
		t.Fatalf("default checklist held by %v", b)
	}
	tr.Add(Work{Name: "delegations", InFlight: func() int { return 1 }})
	if b := tr.BusyWaited(); !slices.Equal(b, []string{"delegations=1"}) {
		t.Fatalf("busy = %v, want [delegations=1]", b)
	}
}

func TestNormalizeSwapWaitFor(t *testing.T) {
	got := NormalizeSwapWaitFor([]string{"schedules", "bogus", "agents"})
	if !slices.Equal(got, []string{"agents", "schedules"}) {
		t.Fatalf("normalized = %v", got)
	}
	if got := NormalizeSwapWaitFor(nil); got == nil || len(got) != 0 {
		t.Fatalf("empty selection = %#v, want empty non-nil", got)
	}
}

func TestBusyBlockingStartLetsHTTPMove(t *testing.T) {
	tr := &Tracker{}
	tr.Add(Work{Name: "http requests", InFlight: func() int { return 1 }})
	tr.Add(Work{Name: "connector ops", InFlight: func() int { return 1 }})
	if b := tr.BusyBlockingStart(); len(b) != 0 {
		t.Fatalf("start held by %v", b)
	}
	// The outgoing process still waits for in-flight requests before exit.
	if b := tr.BusyWaited(); !slices.Equal(b, []string{"http requests=1"}) {
		t.Fatalf("drain waits for %v, want [http requests=1]", b)
	}
	tr.Add(Work{Name: "agent turns", InFlight: func() int { return 2 }})
	if b := tr.BusyBlockingStart(); !slices.Equal(b, []string{"agent turns=2"}) {
		t.Fatalf("start held by %v, want [agent turns=2]", b)
	}
	if b := tr.BusyBlockingStartHuman(); !slices.Equal(b, []string{"2 agents still replying"}) {
		t.Fatalf("human = %v", b)
	}
	// The words for the waited subset match the full list entry for entry,
	// so the panel can tell waited from not-waited by string.
	all := tr.BusyHuman()
	for _, w := range tr.BusyBlockingStartHuman() {
		if !slices.Contains(all, w) {
			t.Fatalf("%q missing from BusyHuman %v", w, all)
		}
	}
}
