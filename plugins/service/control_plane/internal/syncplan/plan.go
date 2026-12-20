// Package syncplan previews a Wick SQLite dataset selection without exporting data.
package syncplan

import (
	"fmt"
	"strings"
)

type Mode string

const (
	Exclude   Mode = "exclude"
	Connector Mode = "connector"
	All       Mode = "all"
	Custom    Mode = "custom"
)

type Selection struct {
	Mode    Mode
	Include []string
	Exclude []string
}

type Table struct {
	Name     string `json:"name"`
	Group    string `json:"group"`
	Selected bool   `json:"selected"`
	Reason   string `json:"reason"`
	Rows     *int64 `json:"rows,omitempty"`
}

type Plan struct {
	Version                     int     `json:"version"`
	Mode                        Mode    `json:"mode"`
	Tables                      []Table `json:"tables"`
	RequiresReview              bool    `json:"requires_review"`
	RequiresTableClassification bool    `json:"requires_table_classification"`
	RequiresOwnerMapping        bool    `json:"requires_owner_mapping"`
	// IncludesConnectorCredentials classifies selected tables, not values or account permission.
	IncludesConnectorCredentials      bool `json:"includes_connector_credentials"`
	IncludesSensitiveConfiguration    bool `json:"includes_sensitive_configuration"`
	RequiresConnectorConfigProjection bool `json:"requires_connector_config_projection"`
	RequiresAccessPolicyMapping       bool `json:"requires_access_policy_mapping"`
}

type tablePolicy struct {
	group        string
	dependencies []string
	credentials  bool
}

var catalog = map[string]tablePolicy{
	"connectors":                    {group: "connector", credentials: true},
	"connector_accounts":            {group: "connector", dependencies: []string{"connectors"}, credentials: true},
	"connector_credential_policies": {group: "connector", dependencies: []string{"connectors"}},
	"connector_operations":          {group: "connector", dependencies: []string{"connectors"}},
	"connector_op_prefs":            {group: "connector", dependencies: []string{"connectors"}},
	"connector_states":              {group: "connector"},
	"custom_connectors":             {group: "connector", credentials: true},
	"custom_connector_mcp_servers":  {group: "connector", credentials: true},
	"connector_runs":                {group: "history"},
	"connector_run_lends":           {group: "history"},
	"connector_usage_daily":         {group: "history"},
	"agent_access_history":          {group: "history"},
	"job_runs":                      {group: "transient_jobs"},
	"wick_cp_outbox":                {group: "transient_jobs"},
	"wick_cp_checkpoint":            {group: "transient_jobs"},
	"plugin_audits":                 {group: "logs"},
	"configs":                       {group: "configuration"},
	"workflows":                     {group: "workflows"},
	"workflow_versions":             {group: "workflows", dependencies: []string{"workflows"}},
	"workflow_test_cases":           {group: "workflows", dependencies: []string{"workflows"}},
	"wick_data_tables":              {group: "data_tables"},
	"wick_data_table_rows":          {group: "data_tables", dependencies: []string{"wick_data_tables"}},
	"users":                         {group: "identity"},
	"wick_pq_binding":               {group: "identity"},
}

func groupOf(name string) string {
	if policy, ok := catalog[name]; ok {
		return policy.group
	}
	return "unclassified"
}

type filters struct {
	tables map[string]bool
	groups map[string]bool
}

func filterSet(values []string, names []string, include bool) (filters, error) {
	knownTables := make(map[string]bool, len(names))
	knownGroups := map[string]bool{"history": true, "logs": true, "worker_runs": true, "transient_jobs": true}
	activeGroups := make(map[string]bool)
	for _, policy := range catalog {
		knownGroups[policy.group] = true
	}
	for _, name := range names {
		knownTables[name] = true
		activeGroups[groupOf(name)] = true
	}
	out := filters{tables: make(map[string]bool), groups: make(map[string]bool)}
	for _, value := range values {
		prefix, name, hasPrefix := strings.Cut(value, ":")
		if !hasPrefix || (prefix != "table" && prefix != "group") {
			prefix, name = "", value
			if knownTables[name] && knownGroups[name] {
				return filters{}, fmt.Errorf("ambiguous filter %q: use table: or group:", name)
			}
		}
		switch {
		case prefix != "group" && knownTables[name]:
			out.tables[name] = true
		case prefix != "table" && knownGroups[name]:
			if include && !activeGroups[name] {
				return filters{}, fmt.Errorf("group %q matches no tables in this database", name)
			}
			out.groups[name] = true
		default:
			return filters{}, fmt.Errorf("unknown table or group %q", value)
		}
	}
	return out, nil
}

func resolve(names []string, selection Selection) (Plan, error) {
	mode := selection.Mode
	if mode == "" {
		mode = Exclude
	}
	if mode != Exclude && mode != Connector && mode != All && mode != Custom {
		return Plan{}, fmt.Errorf("unsupported mode %q", mode)
	}
	if (len(selection.Include) > 0) != (mode == Custom) {
		return Plan{}, fmt.Errorf("custom mode requires include; other modes do not accept it")
	}
	if len(selection.Exclude) > 0 && mode != Exclude && mode != Custom {
		return Plan{}, fmt.Errorf("mode %q does not accept exclude", mode)
	}
	include, err := filterSet(selection.Include, names, true)
	if err != nil {
		return Plan{}, err
	}
	exclude, err := filterSet(selection.Exclude, names, false)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Version: 1, Mode: mode, Tables: make([]Table, 0, len(names))}
	byName := make(map[string]int, len(names))
	for _, name := range names {
		group := groupOf(name)
		explicit := include.tables[name]
		t := Table{Name: name, Group: group, Reason: "not_selected"}
		switch {
		case mode == All:
			t.Selected, t.Reason = true, "full_snapshot"
		case exclude.tables[name] || exclude.groups[group]:
			t.Reason = "explicit_exclusion"
		case mode == Exclude && (group == "history" || group == "logs" || group == "worker_runs" || group == "transient_jobs"):
			t.Reason = "default_exclusion"
		case group == "unclassified" && !explicit:
			t.Reason = "requires_classification"
		case mode == Exclude, mode == Connector && group == "connector", mode == Custom && (explicit || include.groups[group]):
			t.Selected, t.Reason = true, "selected"
		}
		if group == "unclassified" && (mode == All || mode == Exclude || t.Selected) {
			p.RequiresTableClassification = true
			p.RequiresReview = true
		}
		byName[name] = len(p.Tables)
		p.Tables = append(p.Tables, t)
	}
	if mode != All {
		if err := addDependencies(p.Tables, byName); err != nil {
			return Plan{}, err
		}
	}
	for _, table := range p.Tables {
		if !table.Selected {
			continue
		}
		if table.Name == "configs" {
			p.IncludesSensitiveConfiguration = true
		}
		if table.Group == "connector" {
			p.RequiresOwnerMapping = true
			p.RequiresAccessPolicyMapping = true
			p.IncludesConnectorCredentials = p.IncludesConnectorCredentials || catalog[table.Name].credentials
			if mode != All {
				p.RequiresReview = true
				p.RequiresConnectorConfigProjection = true
			}
		}
	}
	return p, nil
}

func addDependencies(tables []Table, byName map[string]int) error {
	var visit func(int) error
	visited := make(map[int]bool)
	visit = func(i int) error {
		if visited[i] {
			return nil
		}
		visited[i] = true
		for _, required := range catalog[tables[i].Name].dependencies {
			j, ok := byName[required]
			if !ok || tables[j].Reason == "explicit_exclusion" || tables[j].Reason == "default_exclusion" {
				return fmt.Errorf("table %q requires %q, which is absent or excluded", tables[i].Name, required)
			}
			if !tables[j].Selected {
				tables[j].Selected, tables[j].Reason = true, "dependency"
			}
			if err := visit(j); err != nil {
				return err
			}
		}
		return nil
	}
	for i := range tables {
		if tables[i].Selected {
			if err := visit(i); err != nil {
				return err
			}
		}
	}
	return nil
}
