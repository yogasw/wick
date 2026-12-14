package upgrade

import (
	"slices"
	"sync/atomic"
)

// swappolicy.go decides which running work a swap waits for.
//
// Waiting for everything made one stuck unit (a sub-agent, a long workflow)
// hold the old generation, and every deploy after it, for as long as it ran.
// The operator picks, per kind of work, whether a swap waits for it. Work of
// an unticked kind does not hold the automatic swap back, and the draining
// process does not wait for it either: it is cut off when that process exits.
//
// Default: wait for agents only. Workflows, schedules and connector calls do
// not hold a swap.

// SwapGroup is one line of the checklist.
type SwapGroup struct {
	Key   string
	Label string
	Hint  string
	// Works are the tracker names (see Register) the line covers.
	Works   []string
	Default bool
}

// SwapGroups lists the checklist in display order. Work names not covered
// here ("http requests" and anything registered later) are always waited for,
// as before: they are short, and nobody chose to skip them.
var SwapGroups = []SwapGroup{
	{
		Key: "agents", Label: "Agents and sub-agents", Default: true,
		Hint:  "Agent replies and delegated sub-agents still running.",
		Works: []string{"agent turns", "delegations"},
	},
	{
		Key: "workflows", Label: "Workflow runs",
		Hint:  "Unticked: a run mid-node is cut off at the swap.",
		Works: []string{"workflow runs"},
	},
	{
		Key: "schedules", Label: "Schedules and cron jobs",
		Hint:  "Unticked: a scheduled message or cron job in progress is cut off.",
		Works: []string{"scheduled messages", "cron jobs"},
	},
	{
		Key: "calls", Label: "Connector and plugin calls",
		Hint:  "Unticked: a connector, plugin or provider install call in flight is cut off.",
		Works: []string{"connector ops", "plugin calls", "service plugin requests", "tool plugin requests", "provider binary installs"},
	},
}

// DefaultSwapWaitFor is the checklist when the operator never saved one.
func DefaultSwapWaitFor() []string {
	var out []string
	for _, g := range SwapGroups {
		if g.Default {
			out = append(out, g.Key)
		}
	}
	return out
}

// swapWaitForFn returns the saved checklist (nil = never saved). Set by the
// server from the user config, read fresh on every call so a process that
// is already draining follows a change saved in its successor.
var swapWaitForFn atomic.Value // func() []string

// SetSwapWaitForSource installs the function that reads the saved checklist.
func SetSwapWaitForSource(fn func() []string) {
	if fn != nil {
		swapWaitForFn.Store(fn)
	}
}

// SwapWaitFor returns the group keys a swap currently waits for.
func SwapWaitFor() []string {
	if fn, ok := swapWaitForFn.Load().(func() []string); ok {
		if keys := fn(); keys != nil {
			return keys
		}
	}
	return DefaultSwapWaitFor()
}

// NormalizeSwapWaitFor keeps known keys only, in display order. The result
// is never nil, so an empty selection is saved as "wait for none of these".
func NormalizeSwapWaitFor(keys []string) []string {
	out := []string{}
	for _, g := range SwapGroups {
		if slices.Contains(keys, g.Key) {
			out = append(out, g.Key)
		}
	}
	return out
}

// waitedFor reports whether a swap waits for work registered as name, given
// the ticked group keys.
func waitedFor(name string, keys []string) bool {
	for _, g := range SwapGroups {
		if slices.Contains(g.Works, name) {
			return slices.Contains(keys, g.Key)
		}
	}
	return true
}

// BusyWaited lists the running work a swap waits for under the current
// checklist — what holds the automatic swap back.
func (t *Tracker) BusyWaited() []string {
	keys := SwapWaitFor()
	return t.busy(func(w Work) bool { return waitedFor(w.Name, keys) })
}

// BusyWaited on the default tracker.
func BusyWaited() []string { return Default.BusyWaited() }

// startUnblocked lists work that never holds back STARTING a swap, whatever
// the checklist says. HTTP requests move on their own: the successor takes
// the listening socket, new requests reach it, and the ones already in
// flight finish in the outgoing process, which still waits for them before
// it exits.
var startUnblocked = []string{"http requests"}

// BusyBlockingStart lists the running work that holds back starting a
// swap: BusyWaited minus the kinds that move to the successor by themselves.
func (t *Tracker) BusyBlockingStart() []string {
	keys := SwapWaitFor()
	return t.busy(func(w Work) bool {
		return !slices.Contains(startUnblocked, w.Name) && waitedFor(w.Name, keys)
	})
}

// BusyBlockingStart on the default tracker.
func BusyBlockingStart() []string { return Default.BusyBlockingStart() }

// BusyBlockingStartHuman is BusyBlockingStart in words.
func (t *Tracker) BusyBlockingStartHuman() []string {
	keys := SwapWaitFor()
	return t.busyHuman(func(w Work) bool {
		return !slices.Contains(startUnblocked, w.Name) && waitedFor(w.Name, keys)
	})
}

// BusyBlockingStartHuman on the default tracker.
func BusyBlockingStartHuman() []string { return Default.BusyBlockingStartHuman() }
