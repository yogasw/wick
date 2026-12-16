package wickmanager

import (
	"errors"
	"sort"
	"strings"
	"time"

	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/sessionworkspace"
	"github.com/yogasw/wick/internal/connectors/tickets"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/wickdocs"
)

// The session_* ops let an admin READ any conversation on the install —
// to find out what went wrong in somebody else's session without reaching
// into its files. They never write: acting inside a session stays with the
// session's own tools, which only answer for the caller's own session.

var errSessionsUnavailable = errors.New("sessions unavailable in this run mode")

type sessionListInput struct {
	Query       string `wick:"desc=Part of the session id or title (case-insensitive)."`
	User        string `wick:"desc=Only sessions started by this wick user id."`
	Origin      string `wick:"desc=Only this origin: slack, telegram, ui, rest, workflow…"`
	ProjectID   string `wick:"desc=Only sessions of this project (agent) id."`
	Status      string `wick:"desc=Only this status (running, idle, …)."`
	ActiveSince string `wick:"desc=Only sessions active since this time: RFC3339, YYYY-MM-DD, or a duration back from now (30m, 6h, 2d)."`
	Limit       int    `wick:"number;desc=Max rows, newest activity first. 0 = 20, max 200."`
}

type sessionGetInput struct {
	SessionID string `wick:"required;desc=Session id (from session_list or usage_sessions)."`
	Order     string `wick:"desc=newest (default) or oldest: which end of the conversation the page starts from."`
	Offset    int    `wick:"number;desc=Messages to skip from that end (use next_offset from the previous page)."`
	Limit     int    `wick:"number;desc=Messages per page. 0 = 20, max 100."`
	Detail    string `wick:"desc=final (default: each turn's text) or trace (also the tool calls and events of each turn)."`
}

type sessionStateInput struct {
	SessionID string `wick:"required;desc=Session id (from session_list or usage_sessions)."`
}

func sessionOps(h *handlers) []connector.Operation {
	return []connector.Operation{
		connector.OpReadOnly("session_list", "List Sessions",
			"Find conversations on the install: one row per session (sub-agent sessions excluded) with id, title, origin, status, project, starting user, agent, ticket, created and last active, newest activity first. Filter by query, user, origin, project_id, status, active_since. Read-only. Access: ADMIN ONLY.",
			sessionListInput{}, h.sessionList, wickdocs.Docs{}),
		connector.OpReadOnly("session_get", "Read Session",
			"Read one conversation, any owner: its meta (title, origin, status, project, user, participants, agents and providers, parent, ticket) plus one page of its messages, paged like ticket_conversation_read (order, offset, limit, detail=final|trace). For debugging what happened in somebody else's session. Read-only. Access: ADMIN ONLY.",
			sessionGetInput{}, h.sessionGet, wickdocs.Docs{}),
		connector.OpReadOnly("session_state", "Session State",
			"The working state of one session, any owner: its live and recent todo checklists, its goal latch, its sub-agent sessions, and its session-workspace connectors (id, base, label, who added it, lifetime and which config keys are set — never the values). Read-only. Access: ADMIN ONLY.",
			sessionStateInput{}, h.sessionState, wickdocs.Docs{}),
	}
}

func (h *handlers) sessionsLayout() (agentconfig.Layout, error) {
	if strings.TrimSpace(h.deps.Sessions.BaseDir) == "" {
		return agentconfig.Layout{}, errSessionsUnavailable
	}
	return h.deps.Sessions, nil
}

// loadSessionFor validates and loads the session an op names.
func loadSessionFor(layout agentconfig.Layout, raw string) (session.Session, error) {
	sid := strings.TrimSpace(raw)
	if sid == "" {
		return session.Session{}, errors.New("session_id is required")
	}
	sess, err := session.Load(layout, sid)
	if err != nil {
		return session.Session{}, errors.New("session not found: " + sid)
	}
	return sess, nil
}

func sessionRow(sess session.Session) map[string]any {
	m := sess.Meta
	row := map[string]any{
		"session_id":  sess.ID,
		"title":       m.Label,
		"origin":      string(m.Origin),
		"status":      string(m.Status),
		"created_at":  fmtSessionTime(m.CreatedAt),
		"last_active": fmtSessionTime(m.LastActive),
	}
	putIf(row, "project_id", m.ProjectID)
	putIf(row, "user_id", m.UserID)
	putIf(row, "agent_id", m.AgentID)
	putIf(row, "ticket_id", m.TicketID)
	putIf(row, "parent_session_id", m.ParentSessionID)
	return row
}

func putIf(m map[string]any, key, val string) {
	if strings.TrimSpace(val) != "" {
		m[key] = val
	}
}

func fmtSessionTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// parseSince reads an absolute time or a duration back from now.
func parseSince(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", raw, time.Local); err == nil {
		return t, nil
	}
	if strings.HasSuffix(raw, "d") {
		if d, err := time.ParseDuration(strings.TrimSuffix(raw, "d") + "h"); err == nil {
			return now.Add(-24 * d), nil
		}
	}
	if d, err := time.ParseDuration(raw); err == nil {
		return now.Add(-d), nil
	}
	return time.Time{}, errors.New("active_since: use RFC3339, YYYY-MM-DD or a duration like 6h / 2d")
}

func (h *handlers) sessionList(c *connector.Ctx) (any, error) {
	start := time.Now()
	user, err := requireAdmin(c.Context())
	defer func() { logOp(user, "session_list", c.Inputs(), err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	layout, err := h.sessionsLayout()
	if err != nil {
		return nil, err
	}
	since, err := parseSince(c.Input("active_since"), time.Now())
	if err != nil {
		return nil, err
	}
	limit := c.InputInt("limit")
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	ids, err := session.List(layout)
	if err != nil {
		return nil, err
	}
	query := strings.ToLower(strings.TrimSpace(c.Input("query")))
	want := func(key, have string) bool {
		w := strings.TrimSpace(c.Input(key))
		return w == "" || strings.EqualFold(w, have)
	}
	var matched []session.Session
	for _, id := range ids {
		sess, lerr := session.Load(layout, id)
		if lerr != nil {
			continue
		}
		m := sess.Meta
		if query != "" && !strings.Contains(strings.ToLower(id), query) && !strings.Contains(strings.ToLower(m.Label), query) {
			continue
		}
		if !want("user", m.UserID) || !want("origin", string(m.Origin)) || !want("project_id", m.ProjectID) || !want("status", string(m.Status)) {
			continue
		}
		if !since.IsZero() && m.LastActive.Before(since) {
			continue
		}
		matched = append(matched, sess)
	}
	sort.SliceStable(matched, func(i, j int) bool {
		return matched[i].Meta.LastActive.After(matched[j].Meta.LastActive)
	})
	total := len(matched)
	if len(matched) > limit {
		matched = matched[:limit]
	}
	rows := make([]map[string]any, 0, len(matched))
	for _, s := range matched {
		rows = append(rows, sessionRow(s))
	}
	return map[string]any{"total": total, "returned": len(rows), "sessions": rows}, nil
}

func (h *handlers) sessionGet(c *connector.Ctx) (any, error) {
	start := time.Now()
	user, err := requireAdmin(c.Context())
	defer func() { logOp(user, "session_get", c.Inputs(), err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	layout, err := h.sessionsLayout()
	if err != nil {
		return nil, err
	}
	sess, err := loadSessionFor(layout, c.Input("session_id"))
	if err != nil {
		return nil, err
	}
	page, err := tickets.ReadConversation(layout, sess.ID, tickets.ConversationPage{
		Offset: c.InputInt("offset"),
		Limit:  c.InputInt("limit"),
		Order:  c.Input("order"),
		Detail: c.Input("detail"),
	})
	if err != nil {
		return nil, err
	}
	meta := sessionRow(sess)
	if len(sess.Meta.Participants) > 0 {
		meta["participants"] = sess.Meta.Participants
	}
	if len(sess.Agents) > 0 {
		agents := make([]map[string]any, 0, len(sess.Agents))
		for _, a := range sess.Agents {
			agents = append(agents, map[string]any{
				"name": a.Name, "provider": a.Provider, "status": a.Status,
				"last_active": fmtSessionTime(a.LastActive),
			})
		}
		meta["agents"] = agents
	}
	page["session"] = meta
	return page, nil
}

func (h *handlers) sessionState(c *connector.Ctx) (any, error) {
	start := time.Now()
	user, err := requireAdmin(c.Context())
	defer func() { logOp(user, "session_state", c.Inputs(), err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	layout, err := h.sessionsLayout()
	if err != nil {
		return nil, err
	}
	sess, err := loadSessionFor(layout, c.Input("session_id"))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"session_id": sess.ID, "title": sess.Meta.Label, "status": string(sess.Meta.Status)}
	if td, terr := session.LoadTodos(layout, sess.ID); terr == nil && td != nil {
		out["todos"] = td
	}
	if g, gerr := session.LoadGoal(layout, sess.ID); gerr == nil && g != nil {
		out["goal"] = g
	}
	if kids, kerr := session.ListChildren(layout, sess.ID); kerr == nil && len(kids) > 0 {
		out["sub_sessions"] = kids
	}
	if insts, ierr := sessionworkspace.List(layout, sess.ID); ierr == nil {
		ws := make([]map[string]any, 0, len(insts))
		for _, in := range insts {
			ws = append(ws, workspaceRow(in))
		}
		out["workspace"] = ws
	}
	return out, nil
}

// workspaceRow describes a session-workspace connector without any of its
// config values: only which keys are set.
func workspaceRow(in sessionworkspace.Instance) map[string]any {
	keys := make([]string, 0, len(in.Config))
	for k, v := range in.Config {
		if strings.TrimSpace(v) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	row := map[string]any{
		"id":         in.ID,
		"base_key":   in.BaseKey,
		"label":      in.Label,
		"config_set": keys,
		"created_by": in.CreatedBy,
		"created_at": in.CreatedAt,
	}
	putIf(row, "expires_at", in.ExpiresAt)
	if in.IdleAfterSec > 0 {
		row["idle_after_sec"] = in.IdleAfterSec
	}
	return row
}
