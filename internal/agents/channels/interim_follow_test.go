package channels

import (
	"sync/atomic"
	"testing"
	"time"
)

// fastFollow shortens FollowDropped's timers for a test.
func fastFollow(t *testing.T) {
	t.Helper()
	p, g, m := droppedPoll, droppedGrace, droppedMax
	t.Cleanup(func() { droppedPoll, droppedGrace, droppedMax = p, g, m })
	droppedPoll, droppedGrace, droppedMax = time.Millisecond, 5*time.Millisecond, time.Minute
}

func withWakePending(t *testing.T, f func(string) bool) {
	t.Helper()
	prev := WakePending
	t.Cleanup(func() { WakePending = prev })
	WakePending = f
}

// follow runs FollowDropped and returns what it posted ("" for nothing)
// once it settled, or after wait.
func follow(t *testing.T, moved func() bool, wait time.Duration) string {
	t.Helper()
	got := make(chan string, 1)
	FollowDropped("sess-a", []string{"task-1"}, "Asked teammate B.", moved, func(s string) { got <- s })
	select {
	case s := <-got:
		return s
	case <-time.After(wait):
		return ""
	}
}

func TestFollowDroppedPostsWhenTeammateEndsSilent(t *testing.T) {
	fastFollow(t)
	var active atomic.Int32
	active.Store(3)
	withTasksActive(t, func([]string) bool { return active.Add(-1) > 0 })
	withWakePending(t, func(string) bool { return false })
	if got := follow(t, func() bool { return false }, time.Second); got != "Asked teammate B." {
		t.Fatalf("posted %q, want the held line", got)
	}
}

func TestFollowDroppedSkipsWhenLeadWoken(t *testing.T) {
	fastFollow(t)
	withTasksActive(t, func([]string) bool { return false })
	withWakePending(t, func(string) bool { return true })
	if got := follow(t, func() bool { return false }, 100*time.Millisecond); got != "" {
		t.Fatalf("posted %q while a reply waits for the lead", got)
	}
}

func TestFollowDroppedSkipsAfterLaterTurn(t *testing.T) {
	fastFollow(t)
	withTasksActive(t, func([]string) bool { return false })
	withWakePending(t, nil)
	if got := follow(t, func() bool { return true }, 100*time.Millisecond); got != "" {
		t.Fatalf("posted %q after a later turn", got)
	}
}

func TestFollowDroppedNeedsTasksAndText(t *testing.T) {
	fastFollow(t)
	withTasksActive(t, func([]string) bool { return false })
	called := make(chan struct{}, 2)
	post := func(string) { called <- struct{}{} }
	FollowDropped("sess-a", nil, "line", func() bool { return false }, post)
	FollowDropped("sess-a", []string{"task-1"}, "  ", func() bool { return false }, post)
	select {
	case <-called:
		t.Fatal("posted without tasks or text")
	case <-time.After(50 * time.Millisecond):
	}
}
