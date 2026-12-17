package syncplan

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateDashboardFixture = flag.Bool("update-dashboard-fixture", false, "regenerate the synthetic dashboard plans")

func TestDashboardFixture(t *testing.T) {
	// Synthetic schema only. The dashboard has no DB, secrets, or ACL reads.
	names := []string{
		"configs", "connector_accounts", "connector_runs", "connectors",
		"custom_connectors", "future_table", "job_runs", "plugin_audits",
		"wick_data_tables", "workflows",
	}
	fixture := struct {
		Version int            `json:"version"`
		Tables  []string       `json:"tables"`
		Modes   map[Mode][]int `json:"modes"`
		Results []any          `json:"results"`
	}{Version: 1, Tables: names, Modes: make(map[Mode][]int)}
	distinct := make(map[string]int)
	for _, mode := range []Mode{All, Connector, Custom, Exclude} {
		n := 1
		if mode == Custom || mode == Exclude {
			n <<= len(names)
		}
		for mask := range n {
			s := Selection{Mode: mode}
			for i, name := range names {
				if mask&(1<<i) == 0 {
					continue
				}
				if mode == Custom {
					s.Include = append(s.Include, "table:"+name)
				} else if mode == Exclude {
					s.Exclude = append(s.Exclude, "table:"+name)
				}
			}
			var result any
			p, err := resolve(names, s)
			if err != nil {
				result = err.Error()
			} else {
				var selected, dependencies, facts int
				for i, table := range p.Tables {
					if table.Name != names[i] {
						t.Fatal("preview changed fixture table order")
					}
					if table.Selected {
						selected |= 1 << i
					}
					if table.Reason == "dependency" {
						dependencies |= 1 << i
					}
				}
				// Compact fixture contract consumed by dashboard/src/model.js.
				for i, enabled := range []bool{
					p.IncludesConnectorCredentials, p.RequiresTableClassification, p.RequiresReview,
					p.RequiresOwnerMapping, p.RequiresAccessPolicyMapping, p.RequiresConnectorConfigProjection,
					p.IncludesSensitiveConfiguration,
				} {
					if enabled {
						facts |= 1 << i
					}
				}
				result = [3]int{selected, dependencies, facts}
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			key := string(encoded)
			index, exists := distinct[key]
			if !exists {
				index = len(fixture.Results)
				distinct[key] = index
				fixture.Results = append(fixture.Results, result)
			}
			fixture.Modes[mode] = append(fixture.Modes[mode], index)
		}
	}
	want, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	path := filepath.Join("..", "..", "..", "wick-control-plane", "dashboard", "src", "demo-plan.generated.json")
	if *updateDashboardFixture {
		if err := os.WriteFile(path, want, 0644); err != nil {
			t.Fatal(err)
		}
	}
	have, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(have, want) {
		t.Fatal("dashboard fixture differs from Go preview: run go test ./internal/controlplane/syncplan -run '^TestDashboardFixture$' -args -update-dashboard-fixture")
	}
}
