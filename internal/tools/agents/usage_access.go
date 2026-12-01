package agents

import (
	"context"
	"errors"

	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/agents/usagereport"
	"github.com/yogasw/wick/internal/connectors"
)

// AgentConnectorAccess lists every Team agent with the connectors it may
// reach: its owner's catalog through the scope a run uses, every level
// but off. A disabled agent keeps its row with no connectors. Feeds the
// usage_connectors report, so a connector added later shows up there as
// soon as an agent's access covers it.
func AgentConnectorAccess(ctx context.Context) ([]usagereport.AgentAccess, error) {
	if globalTeam == nil {
		return nil, errors.New("team is not configured")
	}
	all, err := globalTeam.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	catalogs := map[string][]connectors.CatalogEntry{}
	out := make([]usagereport.AgentAccess, 0, len(all))
	for _, p := range all {
		a := usagereport.AgentAccess{ID: p.ID, Name: globalTeam.MemberOf(p).Name, Handle: p.Handle, OwnerUserID: p.OwnerUserID, Connectors: []usagereport.ConnectorRef{}}
		if !p.Disabled {
			cat, ok := catalogs[p.OwnerUserID]
			if !ok {
				cat, _ = globalTeam.OwnerCatalog(ctx, p.OwnerUserID)
				catalogs[p.OwnerUserID] = cat
			}
			a.Connectors = accessRefs(globalTeam.ScopeForAgent(ctx, p).Level, cat)
		}
		out = append(out, a)
	}
	return out, nil
}

// accessRefs is the catalog entries whose level is not off.
func accessRefs(level func(connectorID string) string, cat []connectors.CatalogEntry) []usagereport.ConnectorRef {
	out := []usagereport.ConnectorRef{}
	for _, e := range cat {
		lv := level(e.Row.ID)
		if lv == "" || lv == team.LevelOff {
			continue
		}
		out = append(out, usagereport.ConnectorRef{ConnectorID: e.Row.ID, Label: e.Row.Label, Key: e.Row.Key, Level: lv})
	}
	return out
}
