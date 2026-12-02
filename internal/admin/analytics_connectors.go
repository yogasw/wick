package admin

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/usagereport"
)

// AgentAccessLister lists every Team agent with the connectors its
// access grants it, read from the same scope a run uses, so a connector
// added later appears without any change to the report.
type AgentAccessLister interface {
	AgentConnectorAccess(ctx context.Context) ([]usagereport.AgentAccess, error)
}

// SetAgentAccess wires usage_connectors' per-agent access lists.
func (h *Handler) SetAgentAccess(l AgentAccessLister) { h.agentAccess = l }

// UsageConnectors is the connector-use report from the durable daily
// rollup: rows per connector (or op, agent, person with group_by), each
// agent's access split into used and never used, and for an admin the
// connectors nobody used and the ones only one agent used. Scope follows
// usage_skills: a non-admin agent session sees only its own agent, a
// non-admin person only their own uses.
func (h *Handler) UsageConnectors(ctx context.Context, q url.Values) (any, error) {
	if h.connectors == nil {
		return nil, errors.New("connectors are not available")
	}
	self := q.Get("scope_self") == "1"
	agent, exact := connectorsScope(q, sessionAgent)
	if !self {
		q = h.resolvePeople(ctx, q)
	}
	win := usagereport.WindowFromQuery(q.Get("window"), q.Get("since"), q.Get("until"), time.Now())
	since, until := usagereport.DayRange(win)
	rows, err := h.connectors.UsageDaily(ctx, since, until)
	if err != nil {
		return nil, err
	}
	var catalog []usagereport.ConnectorRef
	if list, err := h.connectors.List(ctx); err == nil {
		for _, c := range list {
			catalog = append(catalog, usagereport.ConnectorRef{ConnectorID: c.ID, Label: c.Label, Key: c.Key})
		}
	}
	var access []usagereport.AgentAccess
	if h.agentAccess != nil {
		access, _ = h.agentAccess.AgentConnectorAccess(ctx)
	}
	people := csv(q.Get("people"))
	switch {
	case exact:
		// The calling agent: every use of it, whoever asked.
		people = nil
	case self:
		// A person outside an agent session: only their own uses, across
		// the agents they own.
		access = ownedAgents(access, q.Get("scope_user"))
	}
	names := map[string]string{}
	if h.repo != nil {
		if users, err := h.repo.ListUsers(ctx); err == nil {
			for _, u := range users {
				names[u.ID] = u.Name
				if names[u.ID] == "" {
					names[u.ID] = u.Email
				}
			}
		}
	}
	return usagereport.Connectors(win, rows, usagereport.ConnectorsOptions{
		GroupBy:     strings.TrimSpace(q.Get("group_by")),
		Agent:       agent,
		AgentExact:  exact,
		People:      people,
		Fleet:       !self,
		Access:      access,
		Catalog:     catalog,
		PersonLabel: func(id string) string { return names[id] },
	}), nil
}

// connectorsScope is skillsScope for Team agents: a self-scoped call
// from an agent session is pinned to that session's agent (any agent it
// passed is ignored); without one it stays the person's own uses and
// any agent they passed is dropped, so another agent's access list is
// never shown to them.
func connectorsScope(q url.Values, agentOf func(sessionID string) string) (agent string, exact bool) {
	agent = strings.TrimSpace(q.Get("agent"))
	if q.Get("scope_self") != "1" {
		return agent, false
	}
	if sid := q.Get("scope_session"); sid != "" {
		if id := agentOf(sid); id != "" {
			return id, true
		}
	}
	q.Set("people", q.Get("scope_user"))
	return "", false
}

// sessionAgent is the Team agent a session runs as, "" when none.
func sessionAgent(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	s, err := session.Load(agentsLayout, sessionID)
	if err != nil {
		return ""
	}
	return s.Meta.AgentID
}

// ownedAgents keeps the agents userID owns.
func ownedAgents(all []usagereport.AgentAccess, userID string) []usagereport.AgentAccess {
	var out []usagereport.AgentAccess
	for _, a := range all {
		if a.OwnerUserID == userID {
			out = append(out, a)
		}
	}
	return out
}
