package agents

import (
	"testing"

	"github.com/yogasw/wick/internal/entity"
)

// The roster reads each agent's chats from one index built per response;
// it must hold exactly what the per-agent scan returns, in the same order.
func TestAgentChatIndexMatchesAgentSessions(t *testing.T) {
	withTeamWorld(t)
	owner, other := &entity.User{ID: "u1"}, &entity.User{ID: "u2"}
	seedTeamProject(t, "p1", owner.ID)
	a := seedTeamAgent(t, owner.ID, "alpha", "p1")
	b := seedTeamAgent(t, owner.ID, "beta", "p1")

	openChat(t, owner, a.ID, false)
	openChat(t, owner, a.ID, true)
	openChat(t, owner, b.ID, false)

	live := teamLive{chats: agentChatIndex()}
	for _, tc := range []struct{ user, agent string }{
		{owner.ID, a.ID}, {owner.ID, b.ID}, {other.ID, a.ID},
	} {
		want := agentSessions(tc.user, tc.agent)
		got := live.sessionsOf(tc.user, tc.agent)
		if len(want) != len(got) {
			t.Fatalf("%s/%s: index %d chats, scan %d", tc.user, tc.agent, len(got), len(want))
		}
		for i := range want {
			if want[i].ID != got[i].ID {
				t.Fatalf("%s/%s #%d: index %q, scan %q", tc.user, tc.agent, i, got[i].ID, want[i].ID)
			}
		}
	}
	if n := len(live.sessionsOf(owner.ID, a.ID)); n != 2 {
		t.Fatalf("alpha chats = %d, want 2", n)
	}
	// A zero teamLive still answers, through the scan.
	if n := len((teamLive{}).sessionsOf(owner.ID, a.ID)); n != 2 {
		t.Fatalf("fallback alpha chats = %d, want 2", n)
	}
}
