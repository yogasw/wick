package usagereport

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/entity"
)

func connFixture() ([]entity.ConnectorUsageDaily, ConnectorsOptions) {
	at := time.Date(2026, 3, 2, 10, 0, 0, 0, time.Local)
	rows := []entity.ConnectorUsageDaily{
		{Day: "2026-03-02", ConnectorID: "conn-tickets", OperationKey: "get_ticket", AgentID: "agent-a", UserID: "user-1", Source: entity.ConnectorRunSourceMCP, Calls: 5, Errors: 1, FirstAt: at, LastAt: at.Add(time.Hour)},
		{Day: "2026-03-02", ConnectorID: "conn-tickets", OperationKey: "list_tickets", AgentID: "agent-a", UserID: "user-2", Source: entity.ConnectorRunSourceMCP, Calls: 2, FirstAt: at, LastAt: at},
		{Day: "2026-03-02", ConnectorID: "conn-chat", OperationKey: "send", AgentID: "agent-a", UserID: "user-1", Source: entity.ConnectorRunSourceCodeMode, Calls: 1, FirstAt: at, LastAt: at},
		{Day: "2026-03-02", ConnectorID: "conn-chat", OperationKey: "send", AgentID: "agent-b", UserID: "user-3", Source: entity.ConnectorRunSourceMCP, Calls: 3, FirstAt: at, LastAt: at},
	}
	opt := ConnectorsOptions{
		Access: []AgentAccess{
			{ID: "agent-a", Name: "Ops", Handle: "ops", OwnerUserID: "user-1", Connectors: []ConnectorRef{
				{ConnectorID: "conn-tickets", Label: "Tickets", Key: "tickets", Level: "all"},
				{ConnectorID: "conn-wiki", Label: "Wiki", Key: "wiki", Level: "read"},
			}},
			{ID: "agent-b", Name: "Helper", Handle: "helper", OwnerUserID: "user-3", Connectors: []ConnectorRef{
				{ConnectorID: "conn-chat", Label: "Chat", Key: "chat", Level: "all"},
			}},
		},
		Catalog: []ConnectorRef{
			{ConnectorID: "conn-tickets", Label: "Tickets", Key: "tickets"},
			{ConnectorID: "conn-chat", Label: "Chat", Key: "chat"},
			{ConnectorID: "conn-wiki", Label: "Wiki", Key: "wiki"},
			{ConnectorID: "conn-new", Label: "Brand new", Key: "newthing"},
		},
		PersonLabel: func(id string) string { return map[string]string{"user-1": "Person One"}[id] },
	}
	return rows, opt
}

func agentRow(rep ConnectorsReport, id string) *AgentConnectorUsage {
	for i := range rep.Agents {
		if rep.Agents[i].AgentID == id {
			return &rep.Agents[i]
		}
	}
	return nil
}

// An agent's access list splits into used (ops, errors, people) and
// never used; a connector it ran without access is flagged.
func TestConnectorsAgentSplit(t *testing.T) {
	rows, opt := connFixture()
	rep := Connectors(Window{Key: "7d", Label: "Last 7 days"}, rows, opt)
	a := agentRow(rep, "agent-a")
	if a == nil || a.Access != 2 {
		t.Fatalf("agent-a = %+v", a)
	}
	if len(a.NeverUsed) != 1 || a.NeverUsed[0].ConnectorID != "conn-wiki" {
		t.Fatalf("never used = %+v, want the wiki from its access list", a.NeverUsed)
	}
	if len(a.Used) != 2 || a.Used[0].ConnectorID != "conn-tickets" || a.Used[0].Calls != 7 || a.Used[0].Errors != 1 {
		t.Fatalf("used = %+v", a.Used)
	}
	if ops := a.Used[0].Ops; len(ops) != 2 || ops[0].Op != "get_ticket" || ops[0].Calls != 5 {
		t.Fatalf("ops = %+v", ops)
	}
	if p := a.Used[0].People; len(p) != 2 || p[0] != "Person One" || p[1] != "user-2" {
		t.Fatalf("people = %v", p)
	}
	if !a.Used[1].NoAccess || a.Used[1].ConnectorID != "conn-chat" {
		t.Fatalf("use outside the access list must be flagged: %+v", a.Used[1])
	}
}

// A connector added later shows up as never used, with 0 calls, for the
// agent whose access covers it and in the fleet list.
func TestConnectorsNewConnectorAppearsUnused(t *testing.T) {
	rows, opt := connFixture()
	opt.Access[1].Connectors = append(opt.Access[1].Connectors, ConnectorRef{ConnectorID: "conn-new", Label: "Brand new", Level: "all"})
	opt.Fleet = true
	rep := Connectors(Window{Key: "all"}, rows, opt)
	b := agentRow(rep, "agent-b")
	found := false
	for _, c := range b.NeverUsed {
		found = found || c.ConnectorID == "conn-new"
	}
	if !found {
		t.Fatalf("new connector missing from never used: %+v", b)
	}
	for _, r := range rep.Rows {
		if r.Key == "conn-new" {
			t.Fatalf("an unused connector has no usage row: %+v", r)
		}
	}
	ids := map[string]bool{}
	for _, c := range rep.NeverUsed {
		ids[c.ConnectorID] = true
	}
	if !ids["conn-new"] || !ids["conn-wiki"] || len(ids) != 2 {
		t.Fatalf("fleet never used = %+v", rep.NeverUsed)
	}
	if len(rep.SingleAgent) != 1 || rep.SingleAgent[0].ConnectorID != "conn-tickets" {
		t.Fatalf("single agent = %+v", rep.SingleAgent)
	}
	data, _ := json.MarshalIndent(rep, "", "  ")
	t.Logf("usage_connectors example:\n%s", data)
}

// A self-scoped agent sees only its own uses and access, never another
// agent's, and no fleet sections.
func TestConnectorsSelfScopeIsolation(t *testing.T) {
	rows, opt := connFixture()
	opt.Agent, opt.AgentExact = "agent-b", true
	rep := Connectors(Window{Key: "all"}, rows, opt)
	if len(rep.Agents) != 1 || rep.Agents[0].AgentID != "agent-b" {
		t.Fatalf("agents = %+v", rep.Agents)
	}
	if rep.Calls != 3 || rep.NeverUsed != nil || rep.SingleAgent != nil {
		t.Fatalf("report leaks beyond agent-b: %+v", rep)
	}
	for _, r := range rep.Rows {
		for _, a := range r.AgentList {
			if a != "Helper" {
				t.Fatalf("row names another agent: %+v", r)
			}
		}
	}
	// An exact scope does not match a handle: no other agent by name.
	opt.Agent = "ops"
	if rep := Connectors(Window{Key: "all"}, rows, opt); rep.Calls != 0 || len(rep.Agents) != 1 || rep.Agents[0].Access != 0 {
		t.Fatalf("exact scope matched a handle: %+v", rep)
	}
	// A person's scope keeps only their own uses.
	opt.Agent, opt.AgentExact, opt.People = "", false, []string{"user-3"}
	if rep := Connectors(Window{Key: "all"}, rows, opt); rep.Calls != 3 {
		t.Fatalf("person scope calls = %d", rep.Calls)
	}
}

func TestConnectorsGroupBy(t *testing.T) {
	rows, opt := connFixture()
	for _, tc := range []struct {
		by   string
		rows int
		top  string
	}{{"", 2, "conn-tickets"}, {"op", 3, "conn-tickets/get_ticket"}, {"agent", 2, "agent-a"}, {"person", 3, "user-1"}} {
		opt.GroupBy = tc.by
		rep := Connectors(Window{Key: "all"}, rows, opt)
		if len(rep.Rows) != tc.rows || rep.Rows[0].Key != tc.top {
			t.Fatalf("group_by %q rows = %+v", tc.by, rep.Rows)
		}
	}
	if d1, d2 := DayRange(Window{Since: time.Date(2026, 3, 1, 0, 0, 0, 0, time.Local), Until: time.Date(2026, 3, 7, 23, 0, 0, 0, time.Local)}); d1 != "2026-03-01" || d2 != "2026-03-07" {
		t.Fatalf("day range = %s..%s", d1, d2)
	}
}
