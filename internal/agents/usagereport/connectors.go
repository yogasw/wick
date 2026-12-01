package usagereport

import (
	"sort"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/entity"
)

// Connector usage: which connectors (and ops) each agent actually runs,
// against the connectors its access grants it. Built from the durable
// daily rollup (entity.ConnectorUsageDaily), so it reaches past the
// connector_runs purge, and from the live access lists, so a connector
// added later shows up as never used without any change here.

// ConnectorRef names one connector instance; Level is the agent's access
// level on it (all, read, pick) where the ref comes from an access list.
type ConnectorRef struct {
	ConnectorID string `json:"connector_id"`
	Label       string `json:"label,omitempty"`
	Key         string `json:"key,omitempty"`
	Level       string `json:"level,omitempty"`
}

// AgentAccess is one Team agent and the connectors it may reach.
type AgentAccess struct {
	ID          string
	Name        string
	Handle      string
	OwnerUserID string
	Connectors  []ConnectorRef
}

// ConnectorsOptions shapes a connector usage report.
type ConnectorsOptions struct {
	// GroupBy is connector (default), op, agent or person.
	GroupBy string
	// Agent narrows to one agent: id, handle or name. AgentExact matches
	// the id only (a self-scoped caller).
	Agent      string
	AgentExact bool
	// People keeps only uses by these user ids (a person's self scope).
	People []string
	// Fleet adds the admin-only sections: connectors nobody used and
	// connectors only one agent used.
	Fleet bool
	// Access is every agent's access list; Catalog every connector
	// instance (labels, and the fleet's never-used list).
	Access  []AgentAccess
	Catalog []ConnectorRef
	// PersonLabel names a user id; nil shows ids.
	PersonLabel func(id string) string
}

// OpCount is one op's calls for an agent's connector.
type OpCount struct {
	Op     string `json:"op"`
	Calls  int    `json:"calls"`
	Errors int    `json:"errors"`
}

// AgentConnectorUsed is one connector an agent used in the range.
type AgentConnectorUsed struct {
	ConnectorRef
	Calls     int       `json:"calls"`
	Errors    int       `json:"errors"`
	Ops       []OpCount `json:"ops"`
	People    []string  `json:"people,omitempty"`
	FirstUsed string    `json:"first_used,omitempty"`
	LastUsed  string    `json:"last_used,omitempty"`
	// NoAccess marks a use of a connector no longer on the agent's
	// access list.
	NoAccess bool `json:"no_access,omitempty"`
}

// AgentConnectorUsage is one agent: its access split into used and
// never used.
type AgentConnectorUsage struct {
	AgentID   string               `json:"agent_id"`
	Name      string               `json:"name,omitempty"`
	Access    int                  `json:"access"`
	Used      []AgentConnectorUsed `json:"used"`
	NeverUsed []ConnectorRef       `json:"never_used"`
}

// ConnectorUsageRow is one row of the grouped table.
type ConnectorUsageRow struct {
	Key         string   `json:"key"`
	Label       string   `json:"label,omitempty"`
	Calls       int      `json:"calls"`
	Errors      int      `json:"errors"`
	Connectors  int      `json:"connectors"`
	Agents      int      `json:"agents"`
	People      int      `json:"people"`
	FirstUsed   string   `json:"first_used,omitempty"`
	LastUsed    string   `json:"last_used,omitempty"`
	AgentList   []string `json:"agent_list,omitempty"`
	PeopleList  []string `json:"people_list,omitempty"`
	OpList      []string `json:"op_list,omitempty"`
	SingleAgent bool     `json:"single_agent,omitempty"`
}

// ConnectorsReport is the usage_connectors answer.
type ConnectorsReport struct {
	Window      string `json:"window"`
	WindowLabel string `json:"window_label"`
	Since       string `json:"since,omitempty"`
	Until       string `json:"until,omitempty"`
	GroupBy     string `json:"group_by"`
	Agent       string `json:"agent,omitempty"`

	Calls      int `json:"calls"`
	Errors     int `json:"errors"`
	Connectors int `json:"connectors"`

	Rows   []ConnectorUsageRow   `json:"rows"`
	Agents []AgentConnectorUsage `json:"agents"`
	// NeverUsed (fleet only) is every connector nobody used in the range;
	// SingleAgent every connector exactly one agent used.
	NeverUsed   []ConnectorRef `json:"never_used,omitempty"`
	SingleAgent []ConnectorRef `json:"single_agent,omitempty"`
	Note        string         `json:"note,omitempty"`
}

// DayRange is the rollup's day bounds for a window ("" = open end).
func DayRange(w Window) (since, until string) {
	if !w.Since.IsZero() {
		since = w.Since.Local().Format("2006-01-02")
	}
	if !w.Until.IsZero() {
		until = w.Until.Local().Format("2006-01-02")
	}
	return since, until
}

type connAcc struct {
	calls, errors int
	first, last   time.Time
	connectors    map[string]bool
	agents        map[string]bool
	people        map[string]bool
	ops           map[string]bool
}

func newConnAcc() *connAcc {
	return &connAcc{connectors: map[string]bool{}, agents: map[string]bool{}, people: map[string]bool{}, ops: map[string]bool{}}
}

func (a *connAcc) add(r entity.ConnectorUsageDaily) {
	a.calls += r.Calls
	a.errors += r.Errors
	if a.first.IsZero() || r.FirstAt.Before(a.first) {
		a.first = r.FirstAt
	}
	if r.LastAt.After(a.last) {
		a.last = r.LastAt
	}
	a.connectors[r.ConnectorID] = true
	if r.AgentID != "" {
		a.agents[r.AgentID] = true
	}
	if r.UserID != "" {
		a.people[r.UserID] = true
	}
	a.ops[r.ConnectorID+"/"+r.OperationKey] = true
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format(time.RFC3339)
}

// Connectors builds the report from rollup rows already limited to the
// window's days.
func Connectors(w Window, rows []entity.ConnectorUsageDaily, opt ConnectorsOptions) ConnectorsReport {
	rep := ConnectorsReport{Window: w.Key, WindowLabel: w.Label, GroupBy: opt.GroupBy, Rows: []ConnectorUsageRow{}, Agents: []AgentConnectorUsage{}}
	rep.Since, rep.Until = DayRange(w)
	switch rep.GroupBy {
	case "op", "agent", "person":
	default:
		rep.GroupBy = "connector"
	}

	labels := map[string]ConnectorRef{}
	for _, c := range opt.Catalog {
		labels[c.ConnectorID] = c
	}
	agentName := map[string]string{}
	for _, a := range opt.Access {
		agentName[a.ID] = firstNonEmpty(a.Name, a.Handle, a.ID)
		for _, c := range a.Connectors {
			if _, ok := labels[c.ConnectorID]; !ok {
				labels[c.ConnectorID] = ConnectorRef{ConnectorID: c.ConnectorID, Label: c.Label, Key: c.Key}
			}
		}
	}
	person := func(id string) string {
		if opt.PersonLabel != nil {
			if l := opt.PersonLabel(id); l != "" {
				return l
			}
		}
		return id
	}

	// Which agents the report is about.
	var agents []AgentAccess
	if opt.Agent != "" {
		want := strings.ToLower(strings.TrimSpace(opt.Agent))
		for _, a := range opt.Access {
			if a.ID == opt.Agent || (!opt.AgentExact && (strings.ToLower(a.Handle) == want || strings.ToLower(a.Name) == want)) {
				agents = append(agents, a)
				break
			}
		}
		if len(agents) == 0 {
			// Unknown to the access lists (deleted, or not a Team agent):
			// still report its uses.
			agents = []AgentAccess{{ID: opt.Agent}}
		}
		rep.Agent = agents[0].ID
	} else {
		agents = append(agents, opt.Access...)
	}

	people := map[string]bool{}
	for _, p := range opt.People {
		people[p] = true
	}
	var kept []entity.ConnectorUsageDaily
	for _, r := range rows {
		if rep.Agent != "" && r.AgentID != rep.Agent {
			continue
		}
		if len(people) > 0 && !people[r.UserID] {
			continue
		}
		kept = append(kept, r)
	}

	// Grouped rows.
	groups := map[string]*connAcc{}
	used := map[string]bool{}
	for _, r := range kept {
		rep.Calls += r.Calls
		rep.Errors += r.Errors
		used[r.ConnectorID] = true
		var k string
		switch rep.GroupBy {
		case "op":
			k = r.ConnectorID + "/" + r.OperationKey
		case "agent":
			k = r.AgentID
		case "person":
			k = r.UserID
		default:
			k = r.ConnectorID
		}
		g := groups[k]
		if g == nil {
			g = newConnAcc()
			groups[k] = g
		}
		g.add(r)
	}
	rep.Connectors = len(used)
	for k, g := range groups {
		row := ConnectorUsageRow{
			Key: k, Calls: g.calls, Errors: g.errors, Connectors: len(g.connectors),
			Agents: len(g.agents), People: len(g.people),
			FirstUsed: stamp(g.first), LastUsed: stamp(g.last),
		}
		switch rep.GroupBy {
		case "op":
			id, op, _ := strings.Cut(k, "/")
			row.Label = firstNonEmpty(labels[id].Label, id) + " / " + op
		case "agent":
			row.Label = firstNonEmpty(agentName[k], k)
			if k == "" {
				row.Label = "(no agent)"
			}
		case "person":
			row.Label = person(k)
		default:
			row.Label = firstNonEmpty(labels[k].Label, k)
		}
		if rep.GroupBy != "agent" {
			for _, a := range sortedKeys(g.agents) {
				row.AgentList = append(row.AgentList, firstNonEmpty(agentName[a], a))
			}
			row.AgentList = capList(row.AgentList)
			row.SingleAgent = len(g.agents) == 1
		}
		if rep.GroupBy != "person" {
			for _, p := range sortedKeys(g.people) {
				row.PeopleList = append(row.PeopleList, person(p))
			}
			row.PeopleList = capList(row.PeopleList)
		}
		if rep.GroupBy != "op" {
			row.OpList = capList(sortedKeys(g.ops))
		}
		rep.Rows = append(rep.Rows, row)
	}
	sort.Slice(rep.Rows, func(i, j int) bool {
		if rep.Rows[i].Calls != rep.Rows[j].Calls {
			return rep.Rows[i].Calls > rep.Rows[j].Calls
		}
		return rep.Rows[i].Key < rep.Rows[j].Key
	})

	// Per agent: access split into used and never used.
	byAgent := map[string][]entity.ConnectorUsageDaily{}
	for _, r := range kept {
		byAgent[r.AgentID] = append(byAgent[r.AgentID], r)
	}
	for _, a := range agents {
		rep.Agents = append(rep.Agents, agentUsage(a, byAgent[a.ID], labels, person))
	}
	sort.SliceStable(rep.Agents, func(i, j int) bool { return rep.Agents[i].Name < rep.Agents[j].Name })

	if opt.Fleet && rep.Agent == "" {
		rep.NeverUsed = []ConnectorRef{}
		for _, c := range opt.Catalog {
			if !used[c.ConnectorID] {
				rep.NeverUsed = append(rep.NeverUsed, c)
			}
		}
		perConn := map[string]map[string]bool{}
		for _, r := range kept {
			if r.AgentID == "" {
				continue
			}
			if perConn[r.ConnectorID] == nil {
				perConn[r.ConnectorID] = map[string]bool{}
			}
			perConn[r.ConnectorID][r.AgentID] = true
		}
		rep.SingleAgent = []ConnectorRef{}
		for _, id := range sortedKeys(used) {
			if len(perConn[id]) == 1 {
				ref := labels[id]
				ref.ConnectorID = id
				for a := range perConn[id] {
					ref.Label = firstNonEmpty(ref.Label, id) + " (" + firstNonEmpty(agentName[a], a) + ")"
				}
				rep.SingleAgent = append(rep.SingleAgent, ref)
			}
		}
	}
	return rep
}

// agentUsage splits one agent's access list into used and never used,
// adding any connector it used that is no longer on the list.
func agentUsage(a AgentAccess, rows []entity.ConnectorUsageDaily, labels map[string]ConnectorRef, person func(string) string) AgentConnectorUsage {
	out := AgentConnectorUsage{AgentID: a.ID, Name: firstNonEmpty(a.Name, a.Handle, a.ID), Access: len(a.Connectors), Used: []AgentConnectorUsed{}, NeverUsed: []ConnectorRef{}}
	type acc struct {
		used   AgentConnectorUsed
		first  time.Time
		last   time.Time
		ops    map[string]*OpCount
		people map[string]bool
	}
	per := map[string]*acc{}
	for _, r := range rows {
		x := per[r.ConnectorID]
		if x == nil {
			x = &acc{ops: map[string]*OpCount{}, people: map[string]bool{}}
			per[r.ConnectorID] = x
		}
		x.used.Calls += r.Calls
		x.used.Errors += r.Errors
		if x.first.IsZero() || r.FirstAt.Before(x.first) {
			x.first = r.FirstAt
		}
		if r.LastAt.After(x.last) {
			x.last = r.LastAt
		}
		o := x.ops[r.OperationKey]
		if o == nil {
			o = &OpCount{Op: r.OperationKey}
			x.ops[r.OperationKey] = o
		}
		o.Calls += r.Calls
		o.Errors += r.Errors
		if r.UserID != "" {
			x.people[r.UserID] = true
		}
	}
	finish := func(ref ConnectorRef, x *acc) AgentConnectorUsed {
		u := x.used
		u.ConnectorRef = ref
		u.FirstUsed, u.LastUsed = stamp(x.first), stamp(x.last)
		u.Ops = []OpCount{}
		for _, o := range x.ops {
			u.Ops = append(u.Ops, *o)
		}
		sort.Slice(u.Ops, func(i, j int) bool {
			if u.Ops[i].Calls != u.Ops[j].Calls {
				return u.Ops[i].Calls > u.Ops[j].Calls
			}
			return u.Ops[i].Op < u.Ops[j].Op
		})
		for _, p := range sortedKeys(x.people) {
			u.People = append(u.People, person(p))
		}
		u.People = capList(u.People)
		return u
	}
	inAccess := map[string]bool{}
	for _, c := range a.Connectors {
		inAccess[c.ConnectorID] = true
		if x := per[c.ConnectorID]; x != nil {
			out.Used = append(out.Used, finish(c, x))
		} else {
			out.NeverUsed = append(out.NeverUsed, c)
		}
	}
	for _, id := range sortedKeysOf(per) {
		if inAccess[id] {
			continue
		}
		ref := labels[id]
		ref.ConnectorID = id
		u := finish(ref, per[id])
		u.NoAccess = true
		out.Used = append(out.Used, u)
	}
	sort.SliceStable(out.Used, func(i, j int) bool { return out.Used[i].Calls > out.Used[j].Calls })
	return out
}

func sortedKeysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
